package jobs

import "testing"

func TestIsTerminal(t *testing.T) {
	terminal := []JobState{JobStateSucceeded, JobStateFailed, JobStatePartial, JobStateCancelled}
	for _, state := range terminal {
		if !IsTerminal(state) {
			t.Errorf("IsTerminal(%q) = false, want true", state)
		}
	}
	for _, state := range []JobState{
		JobStateCreated, JobStateUploading, JobStateUploaded, JobStateCommitted,
		JobStateValidating, JobStateIngesting, JobStateIndexing, JobState("unknown"),
	} {
		if IsTerminal(state) {
			t.Errorf("IsTerminal(%q) = true, want false", state)
		}
	}
}

func TestCanTransition(t *testing.T) {
	tests := []struct {
		from JobState
		to   JobState
		want bool
	}{
		{JobStateCreated, JobStateUploading, true},
		{JobStateCreated, JobStateFailed, true},
		{JobStateCreated, JobStateCancelled, true},
		{JobStateUploading, JobStateUploaded, true},
		{JobStateUploaded, JobStateCommitted, true},
		{JobStateCommitted, JobStateValidating, true},
		{JobStateValidating, JobStateIngesting, true},
		{JobStateIngesting, JobStateIndexing, true},
		{JobStateIngesting, JobStatePartial, true},
		{JobStateIndexing, JobStateSucceeded, true},
		{JobStateIndexing, JobStatePartial, true},
		{JobStateIndexing, JobStateFailed, true},
		{JobStateCreated, JobStateSucceeded, false},
		{JobStateUploading, JobStateCommitted, false},
		{JobStateCommitted, JobStateIndexing, false},
		{JobStateIngesting, JobStateCancelled, false},
		{JobStateSucceeded, JobStateFailed, false},
		{JobStateFailed, JobStateCreated, false},
		{JobStateCreated, JobStateCreated, false},
		{JobState("unknown"), JobStateFailed, false},
	}
	for _, tt := range tests {
		if got := CanTransition(tt.from, tt.to); got != tt.want {
			t.Errorf("CanTransition(%q, %q) = %v, want %v", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestJobTypeValues(t *testing.T) {
	want := map[JobType]string{
		JobTypeIngest:       "ingest",
		JobTypeFeedback:     "feedback",
		JobTypeRegression:   "regression",
		JobTypeRollback:     "rollback",
		JobTypeEntryUpsert:  "entry_upsert",
		JobTypeEntryEdit:    "entry_edit",
		JobTypeUploadCommit: "upload_commit",
	}
	for typ, value := range want {
		if string(typ) != value {
			t.Errorf("job type = %q, want %q", typ, value)
		}
	}
}
