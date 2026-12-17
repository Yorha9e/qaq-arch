// Package jobs 定义异步写入任务的类型、状态与状态机。
package jobs

import "time"

// JobType 是一次异步写入命令的类型。
type JobType string

const (
	JobTypeIngest           JobType = "ingest"
	JobTypeFeedback         JobType = "feedback"
	JobTypeRegression       JobType = "regression"
	JobTypeRollback         JobType = "rollback"
	JobTypeEntryUpsert      JobType = "entry_upsert"
	JobTypeEntryEdit        JobType = "entry_edit"
	JobTypeUploadCommit     JobType = "upload_commit"
	JobTypeSnapshotRollback JobType = "snapshot_rollback"
)

// JobState 是 job 的生命周期状态。
type JobState string

const (
	JobStateCreated    JobState = "created"
	JobStateUploading  JobState = "uploading"
	JobStateUploaded   JobState = "uploaded"
	JobStateCommitted  JobState = "committed"
	JobStateValidating JobState = "validating"
	JobStateIngesting  JobState = "ingesting"
	JobStateIndexing   JobState = "indexing"
	JobStateSucceeded  JobState = "succeeded"
	JobStateFailed     JobState = "failed"
	JobStatePartial    JobState = "partial"
	JobStateCancelled  JobState = "cancelled"
)

// Job 是 worker 与只读查询层之间传递的 job 读模型。
type Job struct {
	ID               string
	TenantID         string
	Actor            string
	JobType          JobType
	IdempotencyKey   string
	RequestHash      string
	Status           JobState
	Stage            string
	Attempts         int
	LastErrorCode    string
	LastErrorMessage string
	ResultRef        string
	Result           []byte
	FactSeq          int64
	StateVersion     int64
	Revision         int64
	IndexVersion     string
	RequestID        string
	TraceID          string
	PolicyID         string
	PolicyVersion    string
	ConfigHash       string
	// Knowledge profile identity is submission-scoped. It participates in the
	// request hash but is intentionally not persisted as a job column.
	KnowledgeProfileID      string
	KnowledgeProfileVersion string
	KnowledgeConfigHash     string
	ProjectID               string
	OrgID                   string
	Payload                 []byte
	ExpectedStateVersion    *int64
	ExpectedEntryVersion    *int64
	ExpectedSeq             *int64
	CreatedAt               time.Time
	UpdatedAt               time.Time
	FinishedAt              *time.Time
	DeadLettered            bool
	LeaseOwner              string
	LeaseUntil              *time.Time
}

// IsTerminal 报告状态是否已经终态，终态不能再迁移。
func IsTerminal(state JobState) bool {
	switch state {
	case JobStateSucceeded, JobStateFailed, JobStatePartial, JobStateCancelled:
		return true
	default:
		return false
	}
}

// CanTransition 报告状态机是否允许 from → to。
//
// 上传任务按 created → uploading → uploaded → committed 推进；非上传任务
// 可以直接以 committed 或 validating 作为初始状态。ingest 只有在索引 active
// 后才能由调用方写入 succeeded，本函数只约束状态图本身。
func CanTransition(from, to JobState) bool {
	if from == to || IsTerminal(from) {
		return false
	}
	switch from {
	case JobStateCreated:
		return to == JobStateUploading || to == JobStateFailed || to == JobStateCancelled
	case JobStateUploading:
		return to == JobStateUploaded || to == JobStateFailed || to == JobStateCancelled
	case JobStateUploaded:
		return to == JobStateCommitted || to == JobStateFailed || to == JobStateCancelled
	case JobStateCommitted:
		return to == JobStateValidating || to == JobStateFailed || to == JobStateCancelled
	case JobStateValidating:
		return to == JobStateIngesting || to == JobStateIndexing || to == JobStateFailed || to == JobStateCancelled
	case JobStateIngesting:
		return to == JobStateIndexing || to == JobStateFailed || to == JobStatePartial
	case JobStateIndexing:
		return to == JobStateSucceeded || to == JobStateFailed || to == JobStatePartial
	default:
		return false
	}
}
