package qaqd

import (
	"context"
	"regexp"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/feedback"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"github.com/Yorha9e/qaq-arch/internal/upload"
)

var entryIDPattern = regexp.MustCompile(`^e_[a-f0-9]{24}$`)

type feedbackMetricView struct {
	Num int32 `json:"num"`
	Den int32 `json:"den"`
}

type feedbackMetricsView struct {
	SchemaVersion string             `json:"schema_version"`
	Questions     int32              `json:"questions"`
	GT            feedbackMetricView `json:"gt"`
	CurrentRecall feedbackMetricView `json:"current_recall"`
	MachineOK     feedbackMetricView `json:"machine_ok"`
	A0            feedbackMetricView `json:"a0"`
	A3            feedbackMetricView `json:"a3"`
	A4            feedbackMetricView `json:"a4"`
	CrossTalk     feedbackMetricView `json:"cross_talk"`
	OutDomain     feedbackMetricView `json:"out_domain"`
	Noise         feedbackMetricView `json:"noise"`
	InPlaceUnused feedbackMetricView `json:"in_place_unused"`
}

type regressionJobPayload struct {
	Scope         string              `json:"scope"`
	StateVersion  *int64              `json:"state_version"`
	Baseline      feedbackMetricsView `json:"baseline"`
	Candidate     feedbackMetricsView `json:"candidate"`
	CoreDiffCount int32               `json:"core_diff_count"`
	Reason        string              `json:"reason"`
}

type rollbackJobPayload struct {
	Scope                string `json:"scope"`
	ToVersion            int64  `json:"to_version"`
	Reason               string `json:"reason"`
	ExpectedStateVersion *int64 `json:"expected_state_version"`
}

type entryWriteView struct {
	ID           string   `json:"id"`
	Path         string   `json:"path"`
	Section      string   `json:"section"`
	BlockIdx     int32    `json:"block_idx"`
	Text         string   `json:"text"`
	Scope        string   `json:"scope"`
	ProjectID    string   `json:"project_id"`
	Status       string   `json:"status"`
	SourceType   string   `json:"source_type"`
	Version      int64    `json:"version"`
	SupersedesID string   `json:"supersedes_id"`
	AliasOf      string   `json:"alias_of"`
	ConflictWith []string `json:"conflict_with"`
	SourceRef    string   `json:"source_ref"`
}

type entryUpsertJobPayload struct {
	Entry entryWriteView `json:"entry"`
}

type entryEditJobPayload struct {
	EntryID string         `json:"entry_id"`
	Entry   entryWriteView `json:"entry"`
	Reason  string         `json:"reason"`
}

func (s *Server) prepareRegression(ctx context.Context, input *requestContextInput, payload regressionJobPayload) (*commonv1.RequestContext, *workerv1.JobPayload, error) {
	if payload.StateVersion == nil || *payload.StateVersion < 0 {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.state_version is required")
	}
	if payload.CoreDiffCount < 0 {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.core_diff_count must be non-negative")
	}
	projectID, orgID, err := scopeContext(payload.Scope)
	if err != nil {
		return nil, nil, err
	}
	requestContext, snapshot, err := s.buildContext(ctx, input, projectID, orgID)
	if err != nil {
		return nil, nil, err
	}
	if err := validateScopeContext(requestContext, payload.Scope); err != nil {
		return nil, nil, err
	}
	if err := authorizeScope(ctx, requestContext, payload.Scope); err != nil {
		return nil, nil, err
	}
	if !snapshot.FeedbackShadowEnabled {
		return nil, nil, apierr.New(apierr.CodeForbidden, "feedback shadow is disabled by policy")
	}
	baseline := feedbackMetricsFromView(payload.Baseline)
	candidate := feedbackMetricsFromView(payload.Candidate)
	if err := feedback.ValidateGateMetrics(payload.Baseline.SchemaVersion, baseline); err != nil {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "baseline: "+err.Error())
	}
	if err := feedback.ValidateGateMetrics(payload.Candidate.SchemaVersion, candidate); err != nil {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "candidate: "+err.Error())
	}
	return requestContext, &workerv1.JobPayload{
		SchemaVersion: "regression-v1",
		TypedPayload: &workerv1.JobPayload_Regression{Regression: &workerv1.RegressionPayload{
			Scope: payload.Scope, StateVersion: *payload.StateVersion,
			Baseline: feedbackMetricsToProto(payload.Baseline), Candidate: feedbackMetricsToProto(payload.Candidate),
			CoreDiffCount: payload.CoreDiffCount, Reason: payload.Reason,
		}},
	}, nil
}

func (s *Server) prepareRollback(ctx context.Context, input *requestContextInput, payload rollbackJobPayload) (*commonv1.RequestContext, *workerv1.JobPayload, error) {
	if payload.ToVersion < 0 {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.to_version must be non-negative")
	}
	if payload.ExpectedStateVersion != nil && *payload.ExpectedStateVersion < 0 {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.expected_state_version must be non-negative")
	}
	projectID, orgID, err := scopeContext(payload.Scope)
	if err != nil {
		return nil, nil, err
	}
	requestContext, snapshot, err := s.buildContext(ctx, input, projectID, orgID)
	if err != nil {
		return nil, nil, err
	}
	if err := validateScopeContext(requestContext, payload.Scope); err != nil {
		return nil, nil, err
	}
	if err := authorizeScope(ctx, requestContext, payload.Scope); err != nil {
		return nil, nil, err
	}
	if !snapshot.FeedbackShadowEnabled {
		return nil, nil, apierr.New(apierr.CodeForbidden, "feedback shadow is disabled by policy")
	}
	return requestContext, &workerv1.JobPayload{
		SchemaVersion: "rollback-v1",
		TypedPayload: &workerv1.JobPayload_Rollback{Rollback: &workerv1.RollbackPayload{
			Scope: payload.Scope, ToVersion: payload.ToVersion, Reason: payload.Reason,
		}},
	}, nil
}

func (s *Server) prepareEntryUpsert(ctx context.Context, input *requestContextInput, payload entryUpsertJobPayload) (*commonv1.RequestContext, *workerv1.JobPayload, error) {
	entry, err := s.prepareEntry(ctx, input, payload.Entry)
	if err != nil {
		return nil, nil, err
	}
	return entry.Context, &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload:  &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: entry.Proto}},
	}, nil
}

func (s *Server) prepareEntryEdit(ctx context.Context, input *requestContextInput, payload entryEditJobPayload) (*commonv1.RequestContext, *workerv1.JobPayload, error) {
	if !identifierPattern.MatchString(payload.EntryID) {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.entry_id is required")
	}
	entry, err := s.prepareEntry(ctx, input, payload.Entry)
	if err != nil {
		return nil, nil, err
	}
	return entry.Context, &workerv1.JobPayload{
		SchemaVersion: "entry_edit-v1",
		TypedPayload: &workerv1.JobPayload_EntryEdit{EntryEdit: &workerv1.EntryEditPayload{
			EntryId: payload.EntryID, Entry: entry.Proto, Reason: payload.Reason,
		}},
	}, nil
}

type preparedEntry struct {
	Context *commonv1.RequestContext
	Proto   *workerv1.Entry
}

func (s *Server) prepareEntry(ctx context.Context, input *requestContextInput, entry entryWriteView) (preparedEntry, error) {
	if !upload.SafeRelativePath(entry.Path) {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.path must be a safe relative path")
	}
	if strings.TrimSpace(entry.Text) == "" {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.text is required")
	}
	if entry.BlockIdx < 0 || entry.Version < 1 {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.block_idx/version is invalid")
	}
	if entry.ID != "" && !entryIDPattern.MatchString(entry.ID) {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.id must be a canonical e_<24 hex> id")
	}
	if entry.SupersedesID != "" && !identifierPattern.MatchString(entry.SupersedesID) {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.supersedes_id is invalid")
	}
	if entry.AliasOf != "" && !identifierPattern.MatchString(entry.AliasOf) {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.alias_of is invalid")
	}
	for _, targetID := range entry.ConflictWith {
		if !identifierPattern.MatchString(targetID) {
			return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.conflict_with is invalid")
		}
	}
	if entry.Status != "active" && entry.Status != "pending" {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.status must be active or pending")
	}
	switch entry.SourceType {
	case "formal", "project_doc", "meeting", "chat":
	default:
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.source_type is invalid")
	}
	if entry.SourceRef != "" && !sourceRefPattern.MatchString(entry.SourceRef) {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.source_ref is invalid")
	}
	projectID, orgID, err := scopeContext(entry.Scope)
	if err != nil {
		return preparedEntry{}, err
	}
	if entry.ProjectID != "" {
		if projectID != "" && entry.ProjectID != projectID {
			return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.project_id conflicts with scope")
		}
		projectID = entry.ProjectID
	}
	requestContext, _, err := s.buildContext(ctx, input, projectID, orgID)
	if err != nil {
		return preparedEntry{}, err
	}
	if requestContext.ProjectId != "" && entry.ProjectID != "" && requestContext.ProjectId != entry.ProjectID {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.project_id conflicts with context")
	}
	if strings.HasPrefix(entry.Scope, "project:") && requestContext.ProjectId != strings.TrimPrefix(entry.Scope, "project:") {
		return preparedEntry{}, apierr.New(apierr.CodeBadRequest, "payload.entry.scope conflicts with context project_id")
	}
	if err := authorizeScope(ctx, requestContext, entry.Scope); err != nil {
		return preparedEntry{}, err
	}
	if entry.ProjectID == "" {
		entry.ProjectID = requestContext.ProjectId
	}
	return preparedEntry{
		Context: requestContext,
		Proto: &workerv1.Entry{
			Id: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: entry.BlockIdx,
			Text: entry.Text, Scope: entry.Scope, ProjectId: entry.ProjectID, Status: entry.Status,
			SourceType: entry.SourceType, Version: entry.Version, SupersedesId: entry.SupersedesID,
			AliasOf: entry.AliasOf, ConflictWith: append([]string(nil), entry.ConflictWith...),
			SourceRef: entry.SourceRef,
		},
	}, nil
}

func validateScopeContext(requestContext *commonv1.RequestContext, scope string) error {
	switch {
	case strings.HasPrefix(scope, "project:"):
		if requestContext.ProjectId != strings.TrimPrefix(scope, "project:") {
			return apierr.New(apierr.CodeBadRequest, "scope conflicts with context project_id")
		}
	case strings.HasPrefix(scope, "org:"):
		if requestContext.OrgId != strings.TrimPrefix(scope, "org:") {
			return apierr.New(apierr.CodeBadRequest, "scope conflicts with context org_id")
		}
	case scope == "global":
		if requestContext.ProjectId != "" || requestContext.OrgId != "" {
			return apierr.New(apierr.CodeBadRequest, "global scope requires an empty project/org context")
		}
	}
	return nil
}

func scopeContext(scope string) (string, string, error) {
	if !scopePattern.MatchString(scope) {
		return "", "", apierr.New(apierr.CodeBadRequest, "invalid scope")
	}
	if strings.HasPrefix(scope, "project:") {
		return strings.TrimPrefix(scope, "project:"), "", nil
	}
	if strings.HasPrefix(scope, "org:") {
		return "", strings.TrimPrefix(scope, "org:"), nil
	}
	return "", "", nil
}

func authorizeScope(ctx context.Context, requestContext *commonv1.RequestContext, scope string) error {
	claims, _ := transport.ClaimsFromContext(ctx)
	if !claims.CanWriteScope(scope, requestContext.ProjectId) {
		return apierr.New(apierr.CodeForbidden, "scope access denied")
	}
	return nil
}

func feedbackMetricsFromView(view feedbackMetricsView) feedback.Metrics {
	metric := func(item feedbackMetricView) feedback.Metric {
		return feedback.Metric{Num: int(item.Num), Den: int(item.Den)}
	}
	return feedback.Metrics{
		Questions: int(view.Questions), GT: metric(view.GT), CurrentRecall: metric(view.CurrentRecall),
		MachineOK: metric(view.MachineOK), A0: metric(view.A0), A3: metric(view.A3), A4: metric(view.A4),
		CrossTalk: metric(view.CrossTalk), OutDomain: metric(view.OutDomain), Noise: metric(view.Noise),
		InPlaceUnused: metric(view.InPlaceUnused),
	}
}

func feedbackMetricsToProto(view feedbackMetricsView) *workerv1.FeedbackMetrics {
	metric := func(item feedbackMetricView) *workerv1.FeedbackMetric {
		return &workerv1.FeedbackMetric{Num: item.Num, Den: item.Den}
	}
	return &workerv1.FeedbackMetrics{
		SchemaVersion: view.SchemaVersion, Questions: view.Questions,
		Gt: metric(view.GT), CurrentRecall: metric(view.CurrentRecall), MachineOk: metric(view.MachineOK),
		A0: metric(view.A0), A3: metric(view.A3), A4: metric(view.A4), CrossTalk: metric(view.CrossTalk),
		OutDomain: metric(view.OutDomain), Noise: metric(view.Noise), InPlaceUnused: metric(view.InPlaceUnused),
	}
}
