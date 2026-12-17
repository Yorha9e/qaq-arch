package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/feedback"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"google.golang.org/protobuf/encoding/protojson"
)

type persistedFeedbackEvent struct {
	SchemaVersion string          `json:"schema_version"`
	Event         string          `json:"event"`
	JobID         string          `json:"job_id"`
	Payload       json.RawMessage `json:"payload"`
}

type governanceOutcome struct {
	ResultJSON   []byte
	FactSeq      int64
	StateVersion int64
}

func (s *Service) hasJobEffect(ctx context.Context, jobID string) (bool, error) {
	_, err := store.LoadJobEffect(ctx, s.db, jobID)
	if err == nil {
		return true, nil
	}
	if store.IsNoRows(err) {
		return false, nil
	}
	return false, err
}

func (s *Service) executeFeedback(ctx context.Context, job *jobs.Job) error {
	return s.executeGovernance(ctx, job, feedback.OpFeedback)
}

func (s *Service) executeRegression(ctx context.Context, job *jobs.Job) error {
	return s.executeGovernance(ctx, job, feedback.OpFeedbackRegression)
}

func (s *Service) executeRollback(ctx context.Context, job *jobs.Job) error {
	return s.executeGovernance(ctx, job, feedback.OpFeedbackRollback)
}

func (s *Service) executeGovernance(ctx context.Context, job *jobs.Job, op string) error {
	if job.Status == jobs.JobStateValidating {
		if err := s.transition(ctx, job, jobs.JobStateIngesting, string(jobs.JobStateIngesting), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status == jobs.JobStateIngesting {
		outcome, err := s.commitGovernanceEvent(ctx, *job, op)
		if err != nil {
			return err
		}
		if err := s.jobStore.SetJobResult(ctx, job.ID, outcome.ResultJSON); err != nil {
			return mapStoreError(err, job.RequestID)
		}
		job.Result = outcome.ResultJSON
		job.FactSeq = outcome.FactSeq
		job.StateVersion = outcome.StateVersion
		if err := s.transition(ctx, job, jobs.JobStateIndexing, string(jobs.JobStateIndexing), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status == jobs.JobStateIndexing {
		if effect, err := store.LoadJobEffect(ctx, s.db, job.ID); err == nil {
			job.Result = effect.ResultJSON
			job.FactSeq = effect.FactSeq
			var result map[string]any
			if err := json.Unmarshal(effect.ResultJSON, &result); err != nil {
				return apierr.New(apierr.CodeFactStoreUnavailable, "stored job effect is invalid").WithRequestID(job.RequestID)
			}
			if stateVersion, ok := result["state_version"].(float64); ok {
				job.StateVersion = int64(stateVersion)
			}
		} else if !store.IsNoRows(err) {
			return mapStoreError(err, job.RequestID)
		}
	}
	if job.Status != jobs.JobStateIndexing {
		return apierr.New(apierr.CodeConflict, fmt.Sprintf("%s job cannot execute from state %q", op, job.Status)).WithRequestID(job.RequestID)
	}
	// Shadow governance never mutates retrieval facts or the active index. The
	// committed event/projection is the read-your-writes boundary.
	return s.transition(ctx, job, jobs.JobStateSucceeded, string(jobs.JobStateSucceeded), nil, job.ResultRef, job.FactSeq, job.IndexVersion)
}

func (s *Service) commitGovernanceEvent(ctx context.Context, job jobs.Job, op string) (governanceOutcome, error) {
	if effect, err := store.LoadJobEffect(ctx, s.db, job.ID); err == nil {
		if effect.TenantID != job.TenantID || effect.JobType != string(job.JobType) {
			return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, "job effect identity mismatch").WithRequestID(job.RequestID)
		}
		var result map[string]any
		if err := json.Unmarshal(effect.ResultJSON, &result); err != nil {
			return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, "stored job effect is invalid").WithRequestID(job.RequestID)
		}
		stateVersion, _ := result["state_version"].(float64)
		return governanceOutcome{ResultJSON: effect.ResultJSON, FactSeq: effect.FactSeq, StateVersion: int64(stateVersion)}, nil
	} else if !store.IsNoRows(err) {
		return governanceOutcome{}, mapStoreError(err, job.RequestID)
	}

	event, err := feedbackEventFromJob(job, op)
	if err != nil {
		return governanceOutcome{}, err
	}
	if event.Op == feedback.OpFeedback && !event.Legacy {
		if err := s.resolveFeedbackTargets(ctx, job, &event); err != nil {
			return governanceOutcome{}, err
		}
	}
	if event.Op == feedback.OpFeedbackRegression {
		if err := feedback.ValidateGateMetrics(event.BaselineSchemaVersion, *event.Baseline); err != nil {
			return governanceOutcome{}, apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(job.RequestID)
		}
		if err := feedback.ValidateGateMetrics(event.CandidateSchemaVersion, *event.Candidate); err != nil {
			return governanceOutcome{}, apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(job.RequestID)
		}
	}

	projection, bindings, err := s.loadFeedbackProjection(ctx, job.TenantID, event.FeedbackScope, job.RequestID)
	if err != nil {
		return governanceOutcome{}, err
	}
	var nextSeq int64
	if err := s.db.RO().GetContext(ctx, &nextSeq, `SELECT COALESCE(MAX(seq), 0) + 1 FROM events WHERE tenant_id=?`, job.TenantID); err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if event.Op == feedback.OpFeedbackRegression {
		event.StaleBinding = projection.HasStaleBinding(event.FeedbackScope)
	}
	tempRecord := feedback.Record{Seq: nextSeq, WallTs: time.Now().Unix(), Actor: job.Actor, Event: event}
	if err := feedback.ApplyRecord(projection, tempRecord, bindings); err != nil {
		return governanceOutcome{}, mapFeedbackProjectionError(err, job.RequestID)
	}
	if err := finalizeGovernanceEvent(&event, projection, nextSeq); err != nil {
		return governanceOutcome{}, err
	}
	result := governanceResult(job.ID, event, nextSeq)
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeInternal, "encode governance result").WithRequestID(job.RequestID)
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeInternal, "encode feedback event").WithRequestID(job.RequestID)
	}
	wire := persistedFeedbackEvent{SchemaVersion: serviceSchemaVersion, Event: event.Op, JobID: job.ID, Payload: payload}
	wirePayload, err := json.Marshal(wire)
	if err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeInternal, "encode feedback envelope").WithRequestID(job.RequestID)
	}

	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	defer func() { _ = tx.Rollback() }()
	appended, err := store.AppendEventTx(ctx, tx, job.TenantID, job.Actor, wirePayload)
	if err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if appended.Seq != nextSeq {
		return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, "tenant event sequence changed before governance commit").WithRequestID(job.RequestID)
	}
	if _, err := store.AppendOutboxTx(ctx, tx, job.TenantID, job.ID, event.Op, wirePayload); err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if !event.Legacy && event.FeedbackScope != "" {
		state, ok := projection.StateFor(event.FeedbackScope)
		if !ok {
			return governanceOutcome{}, apierr.New(apierr.CodeInternal, "governance projection is missing scope state").WithRequestID(job.RequestID)
		}
		stateJSON, err := json.Marshal(state)
		if err != nil {
			return governanceOutcome{}, apierr.New(apierr.CodeInternal, "encode feedback state").WithRequestID(job.RequestID)
		}
		if err := store.SaveFeedbackStateTx(ctx, tx, store.FeedbackState{
			TenantID: job.TenantID, Scope: event.FeedbackScope, StateVersion: state.StateVersion,
			MaxVersion: projection.Scopes[event.FeedbackScope].MaxVersion, StateHash: state.StateHash,
			DerivedFromSeq: state.DerivedFromSeq, StateJSON: stateJSON,
			StaleBinding: projection.HasStaleBinding(event.FeedbackScope), UpdatedAt: time.Now().UTC(),
		}); err != nil {
			return governanceOutcome{}, mapStoreError(err, job.RequestID)
		}
	}
	if err := store.SaveJobEffectTx(ctx, tx, store.JobEffect{
		JobID: job.ID, TenantID: job.TenantID, JobType: string(job.JobType), Scope: event.FeedbackScope,
		FactSeq: appended.Seq, ResultJSON: resultJSON, CreatedAt: time.Now().UTC(),
	}); err != nil {
		return governanceOutcome{}, mapStoreError(err, job.RequestID)
	}
	if err := tx.Commit(); err != nil {
		return governanceOutcome{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	return governanceOutcome{ResultJSON: resultJSON, FactSeq: appended.Seq, StateVersion: event.StateVersion}, nil
}

func feedbackEventFromJob(job jobs.Job, op string) (feedback.Event, error) {
	var payload workerv1.JobPayload
	if err := protojson.Unmarshal(job.Payload, &payload); err != nil {
		return feedback.Event{}, apierr.New(apierr.CodeBadRequest, "invalid governance payload JSON").WithRequestID(job.RequestID)
	}
	event := feedback.Event{
		Op: op, SchemaVersion: feedback.SchemaVersion, Actor: job.Actor,
		IdempotencyKey: job.IdempotencyKey,
	}
	if job.ExpectedStateVersion != nil {
		event.ExpectedStateVersion = *job.ExpectedStateVersion
		event.ExpectedStateVersionSet = true
	}
	if job.ExpectedEntryVersion != nil {
		event.ExpectedEntryVersion = int(*job.ExpectedEntryVersion)
		event.ExpectedEntryVersionSet = true
	}
	switch op {
	case feedback.OpFeedback:
		item := payload.GetFeedback()
		if item == nil {
			return feedback.Event{}, apierr.New(apierr.CodeBadRequest, "feedback payload is required").WithRequestID(job.RequestID)
		}
		event.TraceID = item.GetTraceId()
		event.Type = item.GetType()
		event.Content = item.GetContent()
		event.CorrelationID = item.GetCorrelationId()
		event.EntityID = item.GetEntityId()
		event.FactKey = item.GetFactKey()
		event.ExpectedAction = item.GetExpectedAction()
		event.CorrectionContent = item.GetCorrectionContent()
		event.CorrectionKind = item.GetCorrectionKind()
		event.Reason = item.GetReason()
		event.FeedbackScope = strings.TrimSpace(item.GetFeedbackScope())
		if event.FeedbackScope == "" {
			event.FeedbackScope = governanceScope(job.ProjectID, job.OrgID)
		}
		if event.FeedbackScope == "" {
			event.Legacy = true
			event.ScopeMarker = feedback.LegacyNoScope
		}
		for _, target := range item.GetTargetRefs() {
			event.TargetRefs = append(event.TargetRefs, feedback.TargetRef{
				Ref: target.GetRef(), EntryID: target.GetEntryId(), ContentHash: target.GetContentHash(),
				EntryVersion: int(target.GetEntryVersion()), Scope: target.GetScope(),
				ProjectID: target.GetProjectId(), Doc: target.GetDoc(),
			})
		}
	case feedback.OpFeedbackRegression:
		item := payload.GetRegression()
		if item == nil {
			return feedback.Event{}, apierr.New(apierr.CodeBadRequest, "regression payload is required").WithRequestID(job.RequestID)
		}
		event.FeedbackScope = strings.TrimSpace(item.GetScope())
		event.Reason = item.GetReason()
		event.StateVersion = item.GetStateVersion()
		if !event.ExpectedStateVersionSet && item.GetStateVersion() > 0 {
			event.ExpectedStateVersion = item.GetStateVersion()
			event.ExpectedStateVersionSet = true
		}
		event.CoreDiffCount = int(item.GetCoreDiffCount())
		baseline := feedbackMetricsFromProto(item.GetBaseline())
		candidate := feedbackMetricsFromProto(item.GetCandidate())
		event.Baseline = &baseline
		event.Candidate = &candidate
		event.BaselineSchemaVersion = item.GetBaseline().GetSchemaVersion()
		event.CandidateSchemaVersion = item.GetCandidate().GetSchemaVersion()
	case feedback.OpFeedbackRollback:
		item := payload.GetRollback()
		if item == nil {
			return feedback.Event{}, apierr.New(apierr.CodeBadRequest, "rollback payload is required").WithRequestID(job.RequestID)
		}
		event.FeedbackScope = strings.TrimSpace(item.GetScope())
		event.RollbackTo = item.GetToVersion()
		event.Reason = item.GetReason()
	default:
		return feedback.Event{}, apierr.New(apierr.CodeBadRequest, "unsupported governance op").WithRequestID(job.RequestID)
	}
	if err := feedback.ValidateEvent(event); err != nil {
		return feedback.Event{}, apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(job.RequestID)
	}
	return event, nil
}

func feedbackMetricsFromProto(item *workerv1.FeedbackMetrics) feedback.Metrics {
	if item == nil {
		return feedback.Metrics{}
	}
	return feedback.Metrics{
		Questions:     int(item.GetQuestions()),
		GT:            feedback.Metric{Num: int(item.GetGt().GetNum()), Den: int(item.GetGt().GetDen())},
		CurrentRecall: feedback.Metric{Num: int(item.GetCurrentRecall().GetNum()), Den: int(item.GetCurrentRecall().GetDen())},
		MachineOK:     feedback.Metric{Num: int(item.GetMachineOk().GetNum()), Den: int(item.GetMachineOk().GetDen())},
		A0:            feedback.Metric{Num: int(item.GetA0().GetNum()), Den: int(item.GetA0().GetDen())},
		A3:            feedback.Metric{Num: int(item.GetA3().GetNum()), Den: int(item.GetA3().GetDen())},
		A4:            feedback.Metric{Num: int(item.GetA4().GetNum()), Den: int(item.GetA4().GetDen())},
		CrossTalk:     feedback.Metric{Num: int(item.GetCrossTalk().GetNum()), Den: int(item.GetCrossTalk().GetDen())},
		OutDomain:     feedback.Metric{Num: int(item.GetOutDomain().GetNum()), Den: int(item.GetOutDomain().GetDen())},
		Noise:         feedback.Metric{Num: int(item.GetNoise().GetNum()), Den: int(item.GetNoise().GetDen())},
		InPlaceUnused: feedback.Metric{Num: int(item.GetInPlaceUnused().GetNum()), Den: int(item.GetInPlaceUnused().GetDen())},
	}
}

func governanceScopeForJob(job *jobs.Job) string {
	var payload workerv1.JobPayload
	if err := protojson.Unmarshal(job.Payload, &payload); err == nil {
		switch {
		case payload.GetFeedback() != nil:
			if scope := strings.TrimSpace(payload.GetFeedback().GetFeedbackScope()); scope != "" {
				return scope
			}
			return governanceScope(job.ProjectID, job.OrgID)
		case payload.GetRegression() != nil:
			return strings.TrimSpace(payload.GetRegression().GetScope())
		case payload.GetRollback() != nil:
			return strings.TrimSpace(payload.GetRollback().GetScope())
		}
	}
	return governanceScope(job.ProjectID, job.OrgID)
}

func governanceScope(projectID, orgID string) string {
	if projectID != "" {
		return "project:" + projectID
	}
	if orgID != "" {
		return "org:" + orgID
	}
	return ""
}

type storeEntryResolver struct {
	ctx      context.Context
	db       *store.DB
	tenantID string
}

func (r storeEntryResolver) Lookup(query feedback.Query) ([]feedback.EntryCandidate, error) {
	var rows []struct {
		ID          string `db:"id"`
		ContentHash string `db:"content_hash"`
		Version     int64  `db:"version"`
		Scope       string `db:"scope"`
		ProjectID   string `db:"project_id"`
		SourceRef   string `db:"source_ref"`
		Path        string `db:"path"`
		Status      string `db:"status"`
	}
	statement := `SELECT id, content_hash, version, scope, project_id, source_ref, path, status FROM entries WHERE tenant_id=?`
	args := []any{r.tenantID}
	if query.EntryID != "" {
		statement += ` AND id=?`
		args = append(args, query.EntryID)
	} else if query.Ref != "" {
		statement += ` AND source_ref=?`
		args = append(args, query.Ref)
	} else {
		return nil, nil
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := r.db.RO().SelectContext(ctx, &rows, statement, args...); err != nil {
		return nil, err
	}
	out := make([]feedback.EntryCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, feedback.EntryCandidate{
			EntryID: row.ID, ContentHash: row.ContentHash, EntryVersion: int(row.Version),
			Scope: row.Scope, ProjectID: row.ProjectID, Ref: row.SourceRef, Doc: row.Path, Status: row.Status,
		})
	}
	return out, nil
}

func (s *Service) resolveFeedbackTargets(ctx context.Context, job jobs.Job, event *feedback.Event) error {
	resolver := storeEntryResolver{ctx: ctx, db: s.db, tenantID: job.TenantID}
	for index, target := range event.TargetRefs {
		resolved, err := feedback.ResolveTargetWith(resolver, event.FeedbackScope, feedback.TargetRequest{
			Ref: target.Ref, Doc: target.Doc, EntryID: target.EntryID, ContentHash: target.ContentHash,
			EntryVersion: target.EntryVersion, Scope: target.Scope, ProjectID: target.ProjectID,
			Type: event.Type, ExpectedEntryVersion: event.ExpectedEntryVersion,
			ExpectedEntryVersionSet: event.ExpectedEntryVersionSet,
		})
		if err != nil {
			return mapFeedbackResolveError(err, job.RequestID)
		}
		event.TargetRefs[index] = resolved
	}
	return nil
}

func (s *Service) loadFeedbackProjection(ctx context.Context, tenantID, scope, requestID string) (*feedback.Projection, map[string]feedback.Binding, error) {
	if err := store.VerifyChain(ctx, s.db, tenantID); err != nil {
		return nil, nil, apierr.New(apierr.CodeValidationFailed, "feedback event chain verification failed").WithRequestID(requestID)
	}
	rows, err := s.db.RO().QueryxContext(ctx, `SELECT seq, wall_ts, actor, payload FROM events WHERE tenant_id=? ORDER BY seq`, tenantID)
	if err != nil {
		return nil, nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	defer rows.Close()
	records := make([]feedback.Record, 0)
	for rows.Next() {
		var seq, wallTS int64
		var actor string
		var raw []byte
		if err := rows.Scan(&seq, &wallTS, &actor, &raw); err != nil {
			return nil, nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
		}
		var wire persistedFeedbackEvent
		if err := json.Unmarshal(raw, &wire); err != nil {
			continue
		}
		if wire.Event != feedback.OpFeedback && wire.Event != feedback.OpFeedbackRegression && wire.Event != feedback.OpFeedbackRollback {
			continue
		}
		event, err := decodePersistedFeedbackEvent(wire, actor)
		if err != nil {
			return nil, nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("decode feedback event %d: %v", seq, err))
		}
		if scope != "" && event.FeedbackScope != scope {
			continue
		}
		records = append(records, feedback.Record{Seq: seq, WallTs: wallTS, Actor: actor, Payload: string(raw), Event: event})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	bindings, err := s.loadFeedbackBindings(ctx, tenantID, scope)
	if err != nil {
		return nil, nil, err
	}
	projection, err := feedback.Project(records, bindings)
	if err != nil {
		return nil, nil, mapFeedbackProjectionError(err, requestID)
	}
	if len(projection.Issues) > 0 {
		return nil, nil, apierr.New(apierr.CodeValidationFailed, "feedback projection hash mismatch").WithRequestID(requestID)
	}
	return projection, bindings, nil
}

func decodePersistedFeedbackEvent(wire persistedFeedbackEvent, actor string) (feedback.Event, error) {
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(wire.Payload, &shape); err != nil {
		return feedback.Event{}, err
	}
	if _, ok := shape["feedback"]; ok {
		var payload workerv1.JobPayload
		if err := protojson.Unmarshal(wire.Payload, &payload); err != nil {
			return feedback.Event{}, err
		}
		item := payload.GetFeedback()
		if item == nil {
			return feedback.Event{}, errors.New("legacy feedback payload missing")
		}
		event := feedback.Event{Op: feedback.OpFeedback, SchemaVersion: feedback.SchemaVersion, Actor: actor,
			TraceID: item.GetTraceId(), Type: item.GetType(), Content: item.GetContent(), CorrelationID: item.GetCorrelationId(),
			EntityID: item.GetEntityId(), FactKey: item.GetFactKey(), FeedbackScope: item.GetFeedbackScope(),
			ExpectedAction: item.GetExpectedAction(), CorrectionContent: item.GetCorrectionContent(),
			CorrectionKind: item.GetCorrectionKind(), Reason: item.GetReason(), IdempotencyKey: wire.JobID}
		if event.FeedbackScope == "" {
			event.Legacy = true
			event.ScopeMarker = feedback.LegacyNoScope
		}
		for _, target := range item.GetTargetRefs() {
			event.TargetRefs = append(event.TargetRefs, feedback.TargetRef{Ref: target.GetRef(), EntryID: target.GetEntryId(),
				ContentHash: target.GetContentHash(), EntryVersion: int(target.GetEntryVersion()), Scope: target.GetScope(),
				ProjectID: target.GetProjectId(), Doc: target.GetDoc()})
		}
		return event, nil
	}
	var event feedback.Event
	if err := json.Unmarshal(wire.Payload, &event); err != nil {
		return feedback.Event{}, err
	}
	if event.Actor == "" {
		event.Actor = actor
	}
	return event, nil
}

func (s *Service) loadFeedbackBindings(ctx context.Context, tenantID, scope string) (map[string]feedback.Binding, error) {
	if scope == "" {
		return map[string]feedback.Binding{}, nil
	}
	rows, err := s.db.RO().QueryxContext(ctx, `SELECT id, content_hash, version, scope, project_id, source_ref, path, status FROM entries WHERE tenant_id=? AND scope=?`, tenantID, scope)
	if err != nil {
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	defer rows.Close()
	snapshots := make([]feedback.EntrySnapshot, 0)
	for rows.Next() {
		var item feedback.EntrySnapshot
		var version int64
		if err := rows.Scan(&item.EntryID, &item.ContentHash, &version, &item.Scope, &item.ProjectID, &item.Ref, &item.Doc, &item.Status); err != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
		}
		item.EntryVersion = int(version)
		snapshots = append(snapshots, item)
	}
	if err := rows.Err(); err != nil {
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	return feedback.BuildBindings(snapshots), nil
}

func finalizeGovernanceEvent(event *feedback.Event, projection *feedback.Projection, seq int64) error {
	if event.Legacy || event.FeedbackScope == "" {
		if len(projection.Legacy) == 0 {
			return apierr.New(apierr.CodeInternal, "legacy feedback transition is missing")
		}
		transition := projection.Legacy[len(projection.Legacy)-1]
		event.Applied = false
		event.ReasonCodes = append([]string(nil), transition.ReasonCodes...)
		return nil
	}
	history := projection.Scopes[event.FeedbackScope]
	if history == nil || len(history.Transitions) == 0 {
		return apierr.New(apierr.CodeInternal, "governance transition is missing")
	}
	transition := history.Transitions[len(history.Transitions)-1]
	state := history.State
	event.StateVersion = state.StateVersion
	event.StateHash = state.StateHash
	event.DerivedFromSeq = state.DerivedFromSeq
	event.ReasonCodes = append([]string(nil), transition.ReasonCodes...)
	event.CacheEpoch = state.CacheEpoch
	event.InvalidationRequired = state.InvalidationRequired
	event.ShadowValidated = state.ShadowValidated
	event.StaleBinding = slices.Contains(transition.ReasonCodes, feedback.ReasonStaleBinding)
	event.Verdict = transition.Verdict
	event.Applied = event.Op == feedback.OpFeedbackRollback ||
		(event.Op == feedback.OpFeedback && !event.StaleBinding) ||
		(event.Op == feedback.OpFeedbackRegression && event.Verdict == feedback.VerdictPass)
	event.DerivedFromSeq = seq
	if event.Op == feedback.OpFeedbackRollback || (event.Op == feedback.OpFeedback && event.StaleBinding) || (event.Op == feedback.OpFeedbackRegression && event.Verdict != feedback.VerdictPass) {
		event.DerivedFromSeq = state.DerivedFromSeq
	}
	return nil
}

func governanceResult(jobID string, event feedback.Event, seq int64) map[string]any {
	result := map[string]any{
		"event_id": "fb_" + jobID, "seq": seq,
		"state_version": event.StateVersion, "idempotent": false,
		"applied_to_runtime": false,
	}
	if event.StateHash != "" {
		result["state_hash"] = event.StateHash
		result["derived_from_seq"] = event.DerivedFromSeq
	}
	switch event.Op {
	case feedback.OpFeedback:
		result["applied"] = event.Applied
		result["reason_codes"] = append([]string(nil), event.ReasonCodes...)
		result["cache_epoch"] = event.CacheEpoch
		result["invalidation_required"] = event.InvalidationRequired
		result["shadow_validated"] = event.ShadowValidated
	case feedback.OpFeedbackRegression:
		result["scope"] = event.FeedbackScope
		result["verdict"] = event.Verdict
		result["reasons"] = append([]string(nil), event.ReasonCodes...)
		result["shadow_validated"] = event.ShadowValidated
	case feedback.OpFeedbackRollback:
		result["scope"] = event.FeedbackScope
		result["rollback_to"] = event.RollbackTo
	}
	return result
}

func mapFeedbackResolveError(err error, requestID string) error {
	kind := feedback.TargetResolveKindOf(err)
	switch kind {
	case feedback.TargetResolveForbidden:
		return apierr.New(apierr.CodeForbidden, err.Error()).WithRequestID(requestID)
	case feedback.TargetResolveConflict:
		return apierr.New(apierr.CodeConflict, err.Error()).WithRequestID(requestID)
	case feedback.TargetResolveNotFound, feedback.TargetResolveInvalid:
		return apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(requestID)
	default:
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestID)
	}
}

func mapFeedbackProjectionError(err error, requestID string) error {
	message := err.Error()
	if strings.Contains(message, "expected_state_version") {
		return apierr.New(apierr.CodeVersionConflict, message).WithRequestID(requestID)
	}
	if strings.Contains(message, "rollback target") {
		return apierr.New(apierr.CodeConflict, message).WithRequestID(requestID)
	}
	if strings.Contains(message, "verdict mismatch") {
		return apierr.New(apierr.CodeValidationFailed, message).WithRequestID(requestID)
	}
	return apierr.New(apierr.CodeValidationFailed, message).WithRequestID(requestID)
}
