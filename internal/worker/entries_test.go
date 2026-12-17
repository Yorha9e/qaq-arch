package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestEntryUpsertEditAndVersionConflict(t *testing.T) {
	service, db := newTestService(t, nil)
	entry := &workerv1.Entry{
		Path: "docs/entry.md", Section: "Section", BlockIdx: 0, Text: "Original entry text",
		Scope: "project:p1", ProjectId: "p1", Status: "active", SourceType: "formal", Version: 1,
	}
	upsert := submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload:  &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: entry}},
	}, "entry-upsert-1", nil, 0)
	upserted := processSubmittedTestJob(t, service, upsert.GetJobId())
	if upserted.Status != jobs.JobStateSucceeded {
		t.Fatalf("upsert status = %q error=%s:%s", upserted.Status, upserted.LastErrorCode, upserted.LastErrorMessage)
	}
	var result struct {
		EntryIDs []string `json:"entry_ids"`
	}
	if err := json.Unmarshal(upserted.Result, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.EntryIDs) != 1 {
		t.Fatalf("upsert result = %+v", result)
	}
	entryID := result.EntryIDs[0]

	duplicate := submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload:  &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: entry}},
	}, "entry-upsert-duplicate", nil, 0)
	duplicated := processSubmittedTestJob(t, service, duplicate.GetJobId())
	if duplicated.Status != jobs.JobStateSucceeded {
		t.Fatalf("duplicate upsert status = %q", duplicated.Status)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("entries after duplicate upsert = %d", count)
	}

	editedEntry := &workerv1.Entry{
		Path: "docs/entry.md", Section: "", BlockIdx: 0, Text: "Edited entry text",
		Scope: "project:p1", ProjectId: "p1", Status: "active", SourceType: "formal", Version: 1,
	}
	expectedVersion := int64(1)
	edit := submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_EDIT, &workerv1.JobPayload{
		SchemaVersion: "entry_edit-v1",
		TypedPayload: &workerv1.JobPayload_EntryEdit{EntryEdit: &workerv1.EntryEditPayload{
			EntryId: entryID, Entry: editedEntry, Reason: "correct text",
		}},
	}, "entry-edit-1", &expectedVersion, 0)
	edited := processSubmittedTestJob(t, service, edit.GetJobId())
	if edited.Status != jobs.JobStateSucceeded {
		t.Fatalf("edit status = %q error=%s:%s", edited.Status, edited.LastErrorCode, edited.LastErrorMessage)
	}
	var oldStatus string
	if err := db.RO().Get(&oldStatus, `SELECT status FROM entries WHERE id=?`, entryID); err != nil {
		t.Fatal(err)
	}
	if oldStatus != "historical" {
		t.Fatalf("old entry status = %q", oldStatus)
	}
	var activeVersion int64
	var activeText, activeSourceRef string
	if err := db.RO().Get(&activeVersion, `SELECT MAX(version) FROM entries WHERE tenant_id=? AND path=? AND status='active'`, "tenant-1", "docs/entry.md"); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&activeText, `SELECT text FROM entries WHERE tenant_id=? AND path=? AND status='active'`, "tenant-1", "docs/entry.md"); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&activeSourceRef, `SELECT source_ref FROM entries WHERE tenant_id=? AND path=? AND status='active'`, "tenant-1", "docs/entry.md"); err != nil {
		t.Fatal(err)
	}
	if activeVersion != 2 || activeText != "Edited entry text" || activeSourceRef != "docs/entry.md#Section~0" {
		t.Fatalf("active entry version=%d text=%q source_ref=%q", activeVersion, activeText, activeSourceRef)
	}
	var editResult struct {
		EntryIDs []string `json:"entry_ids"`
	}
	if err := json.Unmarshal(edited.Result, &editResult); err != nil {
		t.Fatal(err)
	}
	if len(editResult.EntryIDs) != 1 {
		t.Fatalf("edit result = %+v", editResult)
	}
	activeID := editResult.EntryIDs[0]

	staleVersion := int64(1)
	conflict := submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_EDIT, &workerv1.JobPayload{
		SchemaVersion: "entry_edit-v1",
		TypedPayload: &workerv1.JobPayload_EntryEdit{EntryEdit: &workerv1.EntryEditPayload{
			EntryId: activeID, Entry: editedEntry,
		}},
	}, "entry-edit-conflict", &staleVersion, 0)
	conflicted := processSubmittedTestJob(t, service, conflict.GetJobId())
	if conflicted.Status != jobs.JobStateFailed || conflicted.LastErrorCode != string(apierr.CodeVersionConflict) {
		t.Fatalf("version conflict job = %+v", conflicted)
	}
}

func TestEntryUpsertRejectsNonCanonicalID(t *testing.T) {
	service, _ := newTestService(t, nil)
	entry := &workerv1.Entry{Id: "custom-entry-1", Path: "docs/custom.md", Section: "Section", Text: "Custom id",
		Scope: "project:p1", ProjectId: "p1", Status: "active", SourceType: "formal", Version: 1}
	submitted := submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload:  &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: entry}},
	}, "entry-custom-id", nil, 0)
	job := processSubmittedTestJob(t, service, submitted.GetJobId())
	if job.Status != jobs.JobStateFailed || job.LastErrorCode != string(apierr.CodeConflict) {
		t.Fatalf("custom id job = %+v", job)
	}
}

func TestEntryRetryDoesNotDuplicateFacts(t *testing.T) {
	activations := 0
	service, db := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		activations++
		if activations == 1 {
			return nil, errors.New("temporary index outage")
		}
		return activeActivationResponse(request.GetManifest()), nil
	})
	service.maxAttempts = 1
	entry := &workerv1.Entry{Path: "docs/retry-entry.md", Section: "Section", Text: "Retry entry",
		Scope: "project:p1", ProjectId: "p1", Status: "active", SourceType: "formal", Version: 1}
	submitted := submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload:  &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: entry}},
	}, "entry-retry", nil, 0)
	failed := processSubmittedTestJob(t, service, submitted.GetJobId())
	if failed.Status != jobs.JobStateFailed {
		t.Fatalf("first entry job = %+v", failed)
	}
	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	if _, err := service.RetryJob(adminCtx, &workerv1.RetryJobRequest{
		Context: testRequestContext(), JobId: submitted.GetJobId(), Reason: "index recovered", SchemaVersion: serviceSchemaVersion,
	}); err != nil {
		t.Fatal(err)
	}
	succeeded := processSubmittedTestJob(t, service, submitted.GetJobId())
	if succeeded.Status != jobs.JobStateSucceeded {
		t.Fatalf("retry entry job = %+v", succeeded)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("entries after retry = %d", count)
	}
}

func TestEntryUpsertPayloadVersionMismatchFailsTerminally(t *testing.T) {
	service, _ := newTestService(t, nil)
	entry := &workerv1.Entry{
		Path: "docs/version.md", Section: "Rule", Text: "Versioned body",
		Scope: "project:p1", ProjectId: "p1", Status: "active", SourceType: "formal", Version: 1,
	}
	payload := &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload:  &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: entry}},
	}
	first := processSubmittedTestJob(t, service, submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, payload, "entry-version-first", nil, 0).GetJobId())
	if first.Status != jobs.JobStateSucceeded {
		t.Fatalf("first status = %q error=%s:%s", first.Status, first.LastErrorCode, first.LastErrorMessage)
	}
	entry.Version = 2
	conflicted := processSubmittedTestJob(t, service, submitEntryJob(t, service, workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, payload, "entry-version-conflict", nil, 0).GetJobId())
	if conflicted.Status != jobs.JobStateFailed || conflicted.LastErrorCode != string(apierr.CodeVersionConflict) {
		t.Fatalf("payload version conflict = %+v", conflicted)
	}
}

func TestEntryWriteFromJobMapsGovernanceRelations(t *testing.T) {
	payload := &workerv1.JobPayload{
		SchemaVersion: "entry_upsert-v1",
		TypedPayload: &workerv1.JobPayload_EntryUpsert{EntryUpsert: &workerv1.EntryUpsertPayload{Entry: &workerv1.Entry{
			Id: "e_source", AliasOf: "e_target", ConflictWith: []string{"e_b", "e_a"}, Version: 4,
		}}},
	}
	raw, err := protojson.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	write, entryID, err := entryWriteFromJob(jobs.Job{Payload: raw}, jobs.JobTypeEntryUpsert)
	if err != nil {
		t.Fatal(err)
	}
	if entryID != "" || write.ID != "e_source" || write.AliasOf != "e_target" || len(write.ConflictWith) != 2 || write.ConflictWith[0] != "e_b" || write.ConflictWith[1] != "e_a" || write.Version != 4 {
		t.Fatalf("mapped write = %+v, entry_id = %q", write, entryID)
	}
}

func submitEntryJob(t *testing.T, service *Service, jobType workerv1.JobType, payload *workerv1.JobPayload, key string, expectedVersion *int64, expectedState int64) *workerv1.SubmitJobResponse {
	t.Helper()
	response, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context: testRequestContext(), JobType: jobType, IdempotencyKey: key, Payload: payload,
		ExpectedEntryVersion: expectedVersion, ExpectedStateVersion: &expectedState, SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	return response
}
