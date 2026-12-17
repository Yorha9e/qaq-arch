package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/jmoiron/sqlx"
)

// ClaimLeaseDuration 是 worker claim 后持有的默认租约时长。
const ClaimLeaseDuration = 5 * time.Minute

// ErrLeaseLost means the job was claimed or cancelled by another worker.
var ErrLeaseLost = errors.New("store: job lease lost")

// JobStore 定义 job 持久化接口。
type JobStore interface {
	SubmitJob(context.Context, jobs.Job) (jobs.Job, bool, error)
	FindJobByIdempotencyKey(context.Context, string, string, jobs.JobType, string) (jobs.Job, error)
	GetJob(context.Context, string) (jobs.Job, error)
	UpdateJobState(context.Context, string, jobs.JobState, string, int, *apierr.Error, string, int64, int64, string) error
	UpdateJobStateWithLease(context.Context, string, string, int, jobs.JobState, string, int, *apierr.Error, string, int64, int64, string) error
	RenewJobLease(context.Context, string, string, int, time.Time, time.Duration) (bool, error)
	SetJobResult(context.Context, string, []byte) error
	ClaimJob(context.Context, string, time.Time) (jobs.Job, bool, error)
	ClaimJobWithLease(context.Context, string, time.Time, time.Duration) (jobs.Job, bool, error)
	DeferJobRetry(context.Context, string, int, *apierr.Error, time.Time) error
	DeferJobRetryWithLease(context.Context, string, string, int, *apierr.Error, time.Time) error
	CancelJob(context.Context, string) error
}

// SQLiteJobStore 是 JobStore 的 SQLite 实现。
type SQLiteJobStore struct {
	db *DB
}

var _ JobStore = (*SQLiteJobStore)(nil)

// NewJobStore 创建 job store。
func NewJobStore(db *DB) *SQLiteJobStore { return &SQLiteJobStore{db: db} }

type jobRow struct {
	ID                   string        `db:"id"`
	TenantID             string        `db:"tenant_id"`
	Actor                string        `db:"actor"`
	JobType              string        `db:"job_type"`
	IdempotencyKey       string        `db:"idempotency_key"`
	RequestHash          string        `db:"request_hash"`
	Status               string        `db:"status"`
	Stage                string        `db:"stage"`
	Attempts             int           `db:"attempts"`
	LastErrorCode        string        `db:"last_error_code"`
	LastErrorMessage     string        `db:"last_error_message"`
	ResultRef            string        `db:"result_ref"`
	Result               []byte        `db:"result"`
	FactSeq              int64         `db:"fact_seq"`
	StateVersion         int64         `db:"state_version"`
	Revision             int64         `db:"revision"`
	IndexVersion         string        `db:"index_version"`
	RequestID            string        `db:"request_id"`
	TraceID              string        `db:"trace_id"`
	PolicyID             string        `db:"policy_id"`
	PolicyVersion        string        `db:"policy_version"`
	ConfigHash           string        `db:"config_hash"`
	ProjectID            string        `db:"project_id"`
	OrgID                string        `db:"org_id"`
	Payload              []byte        `db:"payload"`
	ExpectedStateVersion sql.NullInt64 `db:"expected_state_version"`
	ExpectedEntryVersion sql.NullInt64 `db:"expected_entry_version"`
	ExpectedSeq          sql.NullInt64 `db:"expected_seq"`
	CreatedAt            int64         `db:"created_at"`
	UpdatedAt            int64         `db:"updated_at"`
	FinishedAt           sql.NullInt64 `db:"finished_at"`
	DeadLettered         bool          `db:"dead_lettered"`
	LeaseOwner           string        `db:"lease_owner"`
	LeaseUntil           sql.NullInt64 `db:"lease_until"`
}

const jobColumns = `id, tenant_id, actor, job_type, idempotency_key, request_hash,
	status, stage, attempts, last_error_code, last_error_message, result_ref, result,
	fact_seq, state_version, revision, index_version, request_id, trace_id, policy_id,
	policy_version, config_hash, project_id, org_id, payload, expected_state_version,
	expected_entry_version, expected_seq, created_at, updated_at, finished_at,
	dead_lettered, lease_owner, lease_until`

func (r jobRow) toJob() jobs.Job {
	job := jobs.Job{
		ID:                   r.ID,
		TenantID:             r.TenantID,
		Actor:                r.Actor,
		JobType:              jobs.JobType(r.JobType),
		IdempotencyKey:       r.IdempotencyKey,
		RequestHash:          r.RequestHash,
		Status:               jobs.JobState(r.Status),
		Stage:                r.Stage,
		Attempts:             r.Attempts,
		LastErrorCode:        r.LastErrorCode,
		LastErrorMessage:     r.LastErrorMessage,
		ResultRef:            r.ResultRef,
		Result:               append([]byte(nil), r.Result...),
		FactSeq:              r.FactSeq,
		StateVersion:         r.StateVersion,
		Revision:             r.Revision,
		IndexVersion:         r.IndexVersion,
		RequestID:            r.RequestID,
		TraceID:              r.TraceID,
		PolicyID:             r.PolicyID,
		PolicyVersion:        r.PolicyVersion,
		ConfigHash:           r.ConfigHash,
		ProjectID:            r.ProjectID,
		OrgID:                r.OrgID,
		Payload:              append([]byte(nil), r.Payload...),
		ExpectedStateVersion: nullInt64Ptr(r.ExpectedStateVersion),
		ExpectedEntryVersion: nullInt64Ptr(r.ExpectedEntryVersion),
		ExpectedSeq:          nullInt64Ptr(r.ExpectedSeq),
		CreatedAt:            time.Unix(0, r.CreatedAt).UTC(),
		UpdatedAt:            time.Unix(0, r.UpdatedAt).UTC(),
		DeadLettered:         r.DeadLettered,
	}
	if r.FinishedAt.Valid {
		finished := time.Unix(0, r.FinishedAt.Int64).UTC()
		job.FinishedAt = &finished
	}
	job.LeaseOwner = r.LeaseOwner
	if r.LeaseUntil.Valid {
		leaseUntil := time.Unix(0, r.LeaseUntil.Int64).UTC()
		job.LeaseUntil = &leaseUntil
	}
	return job
}

type rowGetter interface {
	GetContext(context.Context, interface{}, string, ...interface{}) error
}

func getJobRow(ctx context.Context, q rowGetter, query string, args ...interface{}) (jobRow, error) {
	var row jobRow
	if err := q.GetContext(ctx, &row, query, args...); err != nil {
		return jobRow{}, err
	}
	return row, nil
}

func (s *SQLiteJobStore) readDB() *sqlx.DB {
	if s.db.ro != nil {
		return s.db.ro
	}
	return s.db.rw
}

// SubmitJob 原子创建 job、job.submitted 事件和 outbox 行。幂等命中返回原 job。
func (s *SQLiteJobStore) SubmitJob(ctx context.Context, job jobs.Job) (jobs.Job, bool, error) {
	now := time.Now().UTC()
	if err := prepareNewJob(&job, now); err != nil {
		return jobs.Job{}, false, err
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return jobs.Job{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs
		WHERE tenant_id=? AND actor=? AND job_type=? AND idempotency_key=?`,
		job.TenantID, job.Actor, job.JobType, job.IdempotencyKey)
	if err == nil {
		if existing.RequestHash != job.RequestHash {
			return jobs.Job{}, false, apierr.New(apierr.CodeIdempotencyConflict,
				"idempotency key was already used for a different request")
		}
		if err := tx.Commit(); err != nil {
			return jobs.Job{}, false, err
		}
		return existing.toJob(), true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobs.Job{}, false, fmt.Errorf("store: lookup job idempotency: %w", err)
	}

	if err := insertJobTx(ctx, tx, job); err != nil {
		return jobs.Job{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return jobs.Job{}, false, fmt.Errorf("store: commit submit job: %w", err)
	}
	return job, false, nil
}

// insertJobTx 在同一写事务中插入 job、job.submitted 事件和 outbox 行。
func insertJobTx(ctx context.Context, tx *sqlx.Tx, job jobs.Job) error {
	payload, err := json.Marshal(jobEventPayload("job.submitted", job.ID, job.JobType, job.Status, job.RequestHash))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO jobs(
		id, tenant_id, actor, job_type, idempotency_key, request_hash, status,
		stage, attempts, last_error_code, last_error_message, result_ref, result,
		fact_seq, state_version, index_version, request_id, trace_id, policy_id,
		policy_version, config_hash, project_id, org_id, payload, expected_state_version,
		expected_entry_version, expected_seq, created_at, updated_at, finished_at, dead_lettered)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		job.ID, job.TenantID, job.Actor, job.JobType, job.IdempotencyKey, job.RequestHash,
		job.Status, job.Stage, job.Attempts, job.LastErrorCode, job.LastErrorMessage,
		job.ResultRef, job.Result, job.FactSeq, job.StateVersion, job.IndexVersion, job.RequestID,
		job.TraceID, job.PolicyID, job.PolicyVersion, job.ConfigHash, job.ProjectID,
		job.OrgID, job.Payload, nullableInt64(job.ExpectedStateVersion), nullableInt64(job.ExpectedEntryVersion),
		nullableInt64(job.ExpectedSeq), job.CreatedAt.UnixNano(), job.UpdatedAt.UnixNano(),
		nullableTime(job.FinishedAt), job.DeadLettered); err != nil {
		return fmt.Errorf("store: insert job: %w", err)
	}
	if _, err := AppendEventTx(ctx, tx, job.TenantID, job.Actor, payload); err != nil {
		return err
	}
	if _, err := AppendOutboxTx(ctx, tx, job.TenantID, job.ID, "job.submitted", payload); err != nil {
		return err
	}
	return nil
}

// FindJobByIdempotencyKey 按冻结的完整作用域查找 job。
func (s *SQLiteJobStore) FindJobByIdempotencyKey(ctx context.Context, tenantID, actor string, jobType jobs.JobType, key string) (jobs.Job, error) {
	row, err := getJobRow(ctx, s.readDB(), `SELECT `+jobColumns+` FROM jobs
		WHERE tenant_id=? AND actor=? AND job_type=? AND idempotency_key=?`,
		tenantID, actor, jobType, key)
	if err != nil {
		return jobs.Job{}, err
	}
	return row.toJob(), nil
}

// GetJob 按 job ID 查找 job。
func (s *SQLiteJobStore) GetJob(ctx context.Context, id string) (jobs.Job, error) {
	row, err := getJobRow(ctx, s.readDB(), `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id)
	if err != nil {
		return jobs.Job{}, err
	}
	return row.toJob(), nil
}

// UpdateJobState 校验状态机并原子更新 job、事件和 outbox；仅用于无租约的预提交迁移。
func (s *SQLiteJobStore) UpdateJobState(
	ctx context.Context,
	id string,
	status jobs.JobState,
	stage string,
	attempts int,
	jobErr *apierr.Error,
	resultRef string,
	factSeq int64,
	stateVersion int64,
	indexVersion string,
) error {
	return s.UpdateJobStateWithLease(ctx, id, "", 0, status, stage, attempts, jobErr, resultRef, factSeq, stateVersion, indexVersion)
}

// UpdateJobStateWithLease 要求调用方仍持有当前 job 租约，防止过期 owner 改写状态。
func (s *SQLiteJobStore) UpdateJobStateWithLease(
	ctx context.Context,
	id string,
	leaseOwner string,
	expectedAttempts int,
	status jobs.JobState,
	stage string,
	attempts int,
	jobErr *apierr.Error,
	resultRef string,
	factSeq int64,
	stateVersion int64,
	indexVersion string,
) error {
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id)
	if err != nil {
		return err
	}
	if leaseOwner == "" {
		if current.LeaseOwner != "" {
			return ErrLeaseLost
		}
	} else if current.LeaseOwner != leaseOwner || current.Attempts != expectedAttempts ||
		!current.LeaseUntil.Valid || current.LeaseUntil.Int64 <= time.Now().UnixNano() {
		return ErrLeaseLost
	}
	if !jobs.CanTransition(jobs.JobState(current.Status), status) {
		return apierr.New(apierr.CodeConflict,
			fmt.Sprintf("job cannot transition from %q to %q", current.Status, status))
	}
	if err := updateJobStateTx(ctx, tx, current, status, stage, attempts, jobErr, resultRef, factSeq, stateVersion, indexVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit job state: %w", err)
	}
	return nil
}

// updateJobStateTx 校验并应用状态迁移，同时同步 upload_commit 会话状态。
func updateJobStateTx(
	ctx context.Context,
	tx *sqlx.Tx,
	current jobRow,
	status jobs.JobState,
	stage string,
	attempts int,
	jobErr *apierr.Error,
	resultRef string,
	factSeq int64,
	stateVersion int64,
	indexVersion string,
) error {
	if !jobs.CanTransition(jobs.JobState(current.Status), status) {
		return apierr.New(apierr.CodeConflict,
			fmt.Sprintf("job cannot transition from %q to %q", current.Status, status))
	}
	now := time.Now().UTC()
	errorCode, errorMessage := "", ""
	if jobErr != nil {
		errorCode, errorMessage = string(jobErr.Code), jobErr.Message
	}
	var finishedAt interface{}
	leaseOwner := current.LeaseOwner
	var leaseUntil interface{}
	if current.LeaseUntil.Valid {
		leaseUntil = current.LeaseUntil.Int64
	}
	if jobs.IsTerminal(status) {
		finishedAt = now.UnixNano()
		leaseOwner = ""
		leaseUntil = nil
	}
	deadLettered := current.DeadLettered || stage == "dead_letter"
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status=?, stage=?, attempts=?,
		last_error_code=?, last_error_message=?, result_ref=?, fact_seq=?,
		state_version=?, revision=revision+1, index_version=?, updated_at=?, finished_at=?,
		lease_owner=?, lease_until=?, dead_lettered=? WHERE id=?`,
		status, stage, attempts, errorCode, errorMessage, resultRef, factSeq,
		stateVersion, indexVersion, now.UnixNano(), finishedAt, leaseOwner, leaseUntil, deadLettered, current.ID); err != nil {
		return fmt.Errorf("store: update job state: %w", err)
	}
	if jobs.JobType(current.JobType) == jobs.JobTypeUploadCommit {
		if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET status=?, fact_seq=?, index_version=?, updated_at=? WHERE job_id=?`,
			status, factSeq, indexVersion, now.UnixNano(), current.ID); err != nil {
			return fmt.Errorf("store: sync upload session state: %w", err)
		}
	}
	payload, err := json.Marshal(jobEventPayload("job.state_changed", current.ID, jobs.JobType(current.JobType), status, current.RequestHash))
	if err != nil {
		return err
	}
	if _, err := AppendEventTx(ctx, tx, current.TenantID, current.Actor, payload); err != nil {
		return err
	}
	if _, err := AppendOutboxTx(ctx, tx, current.TenantID, current.ID, "job.state_changed", payload); err != nil {
		return err
	}
	return nil
}

// SetJobResult 持久化 job 的结构化结果，并写入审计事件与 outbox。
func (s *SQLiteJobStore) SetJobResult(ctx context.Context, id string, result []byte) error {
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET result=?, updated_at=? WHERE id=?`, result, now.UnixNano(), id); err != nil {
		return fmt.Errorf("store: update job result: %w", err)
	}
	payload, err := json.Marshal(jobEventPayload("job.result_recorded", id, jobs.JobType(current.JobType), jobs.JobState(current.Status), current.RequestHash))
	if err != nil {
		return err
	}
	if _, err := AppendEventTx(ctx, tx, current.TenantID, current.Actor, payload); err != nil {
		return err
	}
	if _, err := AppendOutboxTx(ctx, tx, current.TenantID, id, "job.result_recorded", payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit job result: %w", err)
	}
	return nil
}

// ClaimJob 为 worker 租约一个可执行 job。同一 job 在租约到期前不会被重复 claim。
func (s *SQLiteJobStore) ClaimJob(ctx context.Context, workerID string, now time.Time) (jobs.Job, bool, error) {
	return s.ClaimJobWithLease(ctx, workerID, now, ClaimLeaseDuration)
}

// CountJobBacklog 统计非终态、且已离开上传生命周期的工作 job。
func (s *SQLiteJobStore) CountJobBacklog(ctx context.Context) (int64, error) {
	var count int64
	if err := s.readDB().GetContext(ctx, &count,
		`SELECT COUNT(*) FROM jobs WHERE `+jobStatusExclusionSQL("jobs.status"),
		jobStatusExclusionArgs()...); err != nil {
		return 0, fmt.Errorf("store: count job backlog: %w", err)
	}
	return count, nil
}

// CountClaimableJobs 统计当前满足 ClaimJobWithLease 条件的 job，不修改租约或尝试次数。
func (s *SQLiteJobStore) CountClaimableJobs(ctx context.Context) (int64, error) {
	filter, args := claimableJobFilter(time.Now().UTC())
	var count int64
	if err := s.readDB().GetContext(ctx, &count,
		`SELECT COUNT(*) FROM jobs `+filter, args...); err != nil {
		return 0, fmt.Errorf("store: count claimable jobs: %w", err)
	}
	return count, nil
}

func jobStatusExclusionSQL(column string) string {
	return column + ` NOT IN (?,?,?,?)
		AND ` + column + ` NOT IN (?,?,?)`
}

func jobStatusExclusionArgs() []interface{} {
	return []interface{}{
		jobs.JobStateSucceeded, jobs.JobStateFailed, jobs.JobStatePartial, jobs.JobStateCancelled,
		jobs.JobStateCreated, jobs.JobStateUploading, jobs.JobStateUploaded,
	}
}

func claimableJobFilter(now time.Time) (string, []interface{}) {
	args := jobStatusExclusionArgs()
	args = append(args, now.UnixNano())
	args = append(args, jobStatusExclusionArgs()...)
	return `WHERE ` + jobStatusExclusionSQL("jobs.status") + `
		AND (lease_until IS NULL OR lease_until <= ?)
		AND NOT EXISTS (
		  SELECT 1 FROM jobs blocker
		  WHERE blocker.tenant_id = jobs.tenant_id
		    AND blocker.id != jobs.id
		    AND ` + jobStatusExclusionSQL("blocker.status") + `
		    AND (blocker.created_at < jobs.created_at OR (blocker.created_at = jobs.created_at AND blocker.id < jobs.id))
		)`, args
}

// ClaimJobWithLease 使用配置的租约，并保证同租户已提交写 job 按创建顺序执行。
func (s *SQLiteJobStore) ClaimJobWithLease(ctx context.Context, workerID string, now time.Time, lease time.Duration) (jobs.Job, bool, error) {
	if lease <= 0 {
		return jobs.Job{}, false, errors.New("store: claim job: lease must be positive")
	}
	if strings.TrimSpace(workerID) == "" {
		return jobs.Job{}, false, errors.New("store: claim job: worker id required")
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return jobs.Job{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	filter, args := claimableJobFilter(now)
	row, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs `+filter+`
		ORDER BY created_at, id LIMIT 1`, args...)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return jobs.Job{}, false, err
		}
		return jobs.Job{}, false, nil
	}
	if err != nil {
		return jobs.Job{}, false, fmt.Errorf("store: find claimable job: %w", err)
	}
	leaseUntil := now.Add(lease).UnixNano()
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET attempts=attempts+1,
		lease_owner=?, lease_until=?, updated_at=? WHERE id=?`,
		workerID, leaseUntil, now.UnixNano(), row.ID)
	if err != nil {
		return jobs.Job{}, false, fmt.Errorf("store: claim job: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return jobs.Job{}, false, err
	}
	if affected != 1 {
		if err := tx.Commit(); err != nil {
			return jobs.Job{}, false, err
		}
		return jobs.Job{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return jobs.Job{}, false, fmt.Errorf("store: commit claim job: %w", err)
	}
	job := row.toJob()
	job.Attempts++
	job.UpdatedAt = now.UTC()
	job.LeaseOwner = workerID
	leaseTime := time.Unix(0, leaseUntil).UTC()
	job.LeaseUntil = &leaseTime
	return job, true, nil
}

// RenewJobLease 延长当前 owner 的租约；job 已终态或 owner/attempt 不匹配时返回 false。
func (s *SQLiteJobStore) RenewJobLease(ctx context.Context, id, workerID string, attempts int, now time.Time, lease time.Duration) (bool, error) {
	if lease <= 0 || strings.TrimSpace(workerID) == "" || attempts <= 0 {
		return false, errors.New("store: renew job: worker id, attempts, and positive lease are required")
	}
	result, err := s.db.RW().ExecContext(ctx, `UPDATE jobs SET lease_until=?, updated_at=?
		WHERE id=? AND lease_owner=? AND attempts=? AND status NOT IN (?,?,?,?)`,
		now.Add(lease).UnixNano(), now.UnixNano(), id, workerID, attempts,
		jobs.JobStateSucceeded, jobs.JobStateFailed, jobs.JobStatePartial, jobs.JobStateCancelled)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}

// DeferJobRetry 保留非终态与阶段，只清除 worker 租约并设置下次可 claim 时间。
func (s *SQLiteJobStore) DeferJobRetry(ctx context.Context, id string, attempts int, jobErr *apierr.Error, nextAttemptAt time.Time) error {
	return s.DeferJobRetryWithLease(ctx, id, "", attempts, jobErr, nextAttemptAt)
}

// DeferJobRetryWithLease 只允许当前租约 owner 安排重试。
func (s *SQLiteJobStore) DeferJobRetryWithLease(ctx context.Context, id, leaseOwner string, attempts int, jobErr *apierr.Error, nextAttemptAt time.Time) error {
	if jobErr == nil || !jobErr.Retryable {
		return apierr.New(apierr.CodeBadRequest, "only retryable errors can be deferred")
	}
	if nextAttemptAt.IsZero() {
		return apierr.New(apierr.CodeBadRequest, "next attempt time is required")
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id)
	if err != nil {
		return err
	}
	if leaseOwner == "" {
		if current.LeaseOwner != "" {
			return ErrLeaseLost
		}
	} else if current.LeaseOwner != leaseOwner || current.Attempts != attempts ||
		!current.LeaseUntil.Valid || current.LeaseUntil.Int64 <= time.Now().UnixNano() {
		return ErrLeaseLost
	}
	if jobs.IsTerminal(jobs.JobState(current.Status)) {
		return apierr.New(apierr.CodeConflict, "terminal job cannot be deferred")
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET attempts=?, last_error_code=?, last_error_message=?,
		lease_owner='', lease_until=?, updated_at=? WHERE id=?`,
		attempts, string(jobErr.Code), jobErr.Message, nextAttemptAt.UnixNano(), now.UnixNano(), id); err != nil {
		return fmt.Errorf("store: defer job retry: %w", err)
	}
	payload, err := json.Marshal(map[string]any{
		"event": "job.retry_scheduled", "job_id": id, "attempts": attempts,
		"error_code": string(jobErr.Code), "next_attempt_at": nextAttemptAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return err
	}
	if _, err := AppendEventTx(ctx, tx, current.TenantID, current.Actor, payload); err != nil {
		return err
	}
	if _, err := AppendOutboxTx(ctx, tx, current.TenantID, id, "job.retry_scheduled", payload); err != nil {
		return err
	}
	return tx.Commit()
}

// CancelJob 将尚未终止的 job 取消，并原子写入事件与 outbox。
func (s *SQLiteJobStore) CancelJob(ctx context.Context, id string) error {
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id)
	if err != nil {
		return err
	}
	if jobs.JobState(current.Status) == jobs.JobStateCancelled {
		if jobs.JobType(current.JobType) == jobs.JobTypeUploadCommit {
			if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET status=?, updated_at=? WHERE job_id=?`,
				jobs.JobStateCancelled, time.Now().UTC().UnixNano(), id); err != nil {
				return fmt.Errorf("store: sync cancelled upload session: %w", err)
			}
		}
		return tx.Commit()
	}
	if !jobs.CanTransition(jobs.JobState(current.Status), jobs.JobStateCancelled) {
		return apierr.New(apierr.CodeConflict,
			fmt.Sprintf("job cannot transition from %q to %q", current.Status, jobs.JobStateCancelled))
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status=?, stage=?, updated_at=?,
		finished_at=?, lease_owner='', lease_until=NULL WHERE id=?`,
		jobs.JobStateCancelled, jobs.JobStateCancelled, now.UnixNano(), now.UnixNano(), id); err != nil {
		return fmt.Errorf("store: cancel job: %w", err)
	}
	if jobs.JobType(current.JobType) == jobs.JobTypeUploadCommit {
		if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET status=?, updated_at=? WHERE job_id=?`,
			jobs.JobStateCancelled, now.UnixNano(), id); err != nil {
			return fmt.Errorf("store: cancel upload session: %w", err)
		}
	}
	payload, err := json.Marshal(jobEventPayload("job.cancelled", id, jobs.JobType(current.JobType), jobs.JobStateCancelled, current.RequestHash))
	if err != nil {
		return err
	}
	if _, err := AppendEventTx(ctx, tx, current.TenantID, current.Actor, payload); err != nil {
		return err
	}
	if _, err := AppendOutboxTx(ctx, tx, current.TenantID, id, "job.cancelled", payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit cancel job: %w", err)
	}
	return nil
}

func prepareNewJob(job *jobs.Job, now time.Time) error {
	if strings.TrimSpace(job.TenantID) == "" {
		return apierr.New(apierr.CodeBadRequest, "job tenant_id is required")
	}
	if strings.TrimSpace(job.Actor) == "" {
		return apierr.New(apierr.CodeBadRequest, "job actor is required")
	}
	if strings.TrimSpace(job.IdempotencyKey) == "" {
		return apierr.New(apierr.CodeBadRequest, "job idempotency_key is required")
	}
	if !validJobType(job.JobType) {
		return apierr.New(apierr.CodeBadRequest, "unsupported job_type")
	}
	if job.Status == "" {
		if job.JobType == jobs.JobTypeUploadCommit {
			job.Status = jobs.JobStateCreated
		} else {
			job.Status = jobs.JobStateCommitted
		}
	}
	switch job.Status {
	case jobs.JobStateCreated, jobs.JobStateCommitted, jobs.JobStateValidating:
	default:
		return apierr.New(apierr.CodeBadRequest, "new job has invalid initial status")
	}
	if job.ID == "" {
		id, err := randomID("job_")
		if err != nil {
			return err
		}
		job.ID = id
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	if job.UpdatedAt.IsZero() {
		job.UpdatedAt = now
	}
	if job.RequestHash == "" {
		job.RequestHash = hashJobRequest(*job)
	}
	if job.Payload == nil {
		job.Payload = []byte{}
	}
	if job.Result == nil {
		job.Result = []byte{}
	}
	return nil
}

func validJobType(typ jobs.JobType) bool {
	switch typ {
	case jobs.JobTypeIngest, jobs.JobTypeFeedback, jobs.JobTypeRegression,
		jobs.JobTypeRollback, jobs.JobTypeEntryUpsert, jobs.JobTypeEntryEdit,
		jobs.JobTypeUploadCommit, jobs.JobTypeSnapshotRollback:
		return true
	default:
		return false
	}
}

type jobRequestIdentity struct {
	TenantID            string `json:"tenant_id"`
	Actor               string `json:"actor"`
	JobType             string `json:"job_type"`
	ProjectID           string `json:"project_id"`
	OrgID               string `json:"org_id"`
	PolicyID            string `json:"policy_id"`
	KnowledgeProfileID  string `json:"knowledge_profile_id,omitempty"`
	KnowledgeConfigHash string `json:"knowledge_config_hash,omitempty"`
	Payload             []byte `json:"payload"`
}

func hashJobRequest(job jobs.Job) string {
	payload := job.Payload
	if payload == nil {
		payload = []byte{}
	}
	encoded, _ := json.Marshal(jobRequestIdentity{
		TenantID: job.TenantID, Actor: job.Actor, JobType: string(job.JobType),
		ProjectID: job.ProjectID, OrgID: job.OrgID, PolicyID: job.PolicyID,
		KnowledgeProfileID:  job.KnowledgeProfileID,
		KnowledgeConfigHash: job.KnowledgeConfigHash, Payload: payload,
	})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type jobEventPayloadDTO struct {
	Event       string `json:"event"`
	JobID       string `json:"job_id"`
	JobType     string `json:"job_type"`
	Status      string `json:"status"`
	RequestHash string `json:"request_hash"`
}

func jobEventPayload(event, id string, jobType jobs.JobType, status jobs.JobState, requestHash string) jobEventPayloadDTO {
	return jobEventPayloadDTO{
		Event: event, JobID: id, JobType: string(jobType), Status: string(status), RequestHash: requestHash,
	}
}

func nullableTime(value *time.Time) interface{} {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}

func nullInt64Ptr(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	pointer := value.Int64
	return &pointer
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func randomID(prefix string) (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("store: generate id: %w", err)
	}
	return prefix + hex.EncodeToString(buf[:]), nil
}
