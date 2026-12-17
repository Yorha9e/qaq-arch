package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
)

// FeedbackState is the durable current shadow projection for one tenant/scope.
// Full version history remains auditable in the tenant event chain.
type FeedbackState struct {
	TenantID       string
	Scope          string
	StateVersion   int64
	MaxVersion     int64
	StateHash      string
	DerivedFromSeq int64
	StateJSON      []byte
	StaleBinding   bool
	UpdatedAt      time.Time
}

// JobEffect makes a committed governance/entry effect discoverable on retry.
type JobEffect struct {
	JobID        string
	TenantID     string
	JobType      string
	Scope        string
	FactSeq      int64
	IndexVersion string
	ResultJSON   []byte
	CreatedAt    time.Time
}

type feedbackStateRow struct {
	TenantID       string `db:"tenant_id"`
	Scope          string `db:"scope"`
	StateVersion   int64  `db:"state_version"`
	MaxVersion     int64  `db:"max_version"`
	StateHash      string `db:"state_hash"`
	DerivedFromSeq int64  `db:"derived_from_seq"`
	StateJSON      []byte `db:"state_json"`
	StaleBinding   int    `db:"stale_binding"`
	UpdatedAt      int64  `db:"updated_at"`
}

type jobEffectRow struct {
	JobID        string `db:"job_id"`
	TenantID     string `db:"tenant_id"`
	JobType      string `db:"job_type"`
	Scope        string `db:"scope"`
	FactSeq      int64  `db:"fact_seq"`
	IndexVersion string `db:"index_version"`
	ResultJSON   []byte `db:"result_json"`
	CreatedAt    int64  `db:"created_at"`
}

// LoadFeedbackState returns sql.ErrNoRows when the scope has no projection yet.
func LoadFeedbackState(ctx context.Context, db *DB, tenantID, scope string) (FeedbackState, error) {
	if db == nil {
		return FeedbackState{}, errors.New("store: feedback state database is required")
	}
	readDB := db.ro
	if readDB == nil {
		readDB = db.rw
	}
	var row feedbackStateRow
	if err := readDB.GetContext(ctx, &row, `SELECT tenant_id, scope, state_version, max_version,
		state_hash, derived_from_seq, state_json, stale_binding, updated_at
		FROM feedback_states WHERE tenant_id=? AND scope=?`, tenantID, scope); err != nil {
		return FeedbackState{}, err
	}
	return FeedbackState{
		TenantID: row.TenantID, Scope: row.Scope, StateVersion: row.StateVersion,
		MaxVersion: row.MaxVersion, StateHash: row.StateHash, DerivedFromSeq: row.DerivedFromSeq,
		StateJSON: append([]byte(nil), row.StateJSON...), StaleBinding: row.StaleBinding != 0,
		UpdatedAt: time.Unix(0, row.UpdatedAt).UTC(),
	}, nil
}

// SaveFeedbackStateTx upserts the current projection inside the caller's transaction.
func SaveFeedbackStateTx(ctx context.Context, tx *sqlx.Tx, state FeedbackState) error {
	if tx == nil {
		return errors.New("store: feedback state transaction is required")
	}
	if state.TenantID == "" || state.Scope == "" || len(state.StateJSON) == 0 {
		return errors.New("store: feedback state required fields missing")
	}
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO feedback_states(
		tenant_id, scope, state_version, max_version, state_hash, derived_from_seq,
		state_json, stale_binding, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(tenant_id, scope) DO UPDATE SET
			state_version=excluded.state_version,
			max_version=excluded.max_version,
			state_hash=excluded.state_hash,
			derived_from_seq=excluded.derived_from_seq,
			state_json=excluded.state_json,
			stale_binding=excluded.stale_binding,
			updated_at=excluded.updated_at`,
		state.TenantID, state.Scope, state.StateVersion, state.MaxVersion, state.StateHash,
		state.DerivedFromSeq, state.StateJSON, boolInt(state.StaleBinding), state.UpdatedAt.UnixNano())
	if err != nil {
		return fmt.Errorf("store: save feedback state: %w", err)
	}
	return nil
}

// LoadJobEffect returns sql.ErrNoRows when the job has no committed effect.
func LoadJobEffect(ctx context.Context, db *DB, jobID string) (JobEffect, error) {
	if db == nil {
		return JobEffect{}, errors.New("store: job effect database is required")
	}
	readDB := db.ro
	if readDB == nil {
		readDB = db.rw
	}
	var row jobEffectRow
	if err := readDB.GetContext(ctx, &row, `SELECT job_id, tenant_id, job_type, scope,
		fact_seq, index_version, result_json, created_at FROM job_effects WHERE job_id=?`, jobID); err != nil {
		return JobEffect{}, err
	}
	return JobEffect{
		JobID: row.JobID, TenantID: row.TenantID, JobType: row.JobType, Scope: row.Scope,
		FactSeq: row.FactSeq, IndexVersion: row.IndexVersion,
		ResultJSON: append([]byte(nil), row.ResultJSON...), CreatedAt: time.Unix(0, row.CreatedAt).UTC(),
	}, nil
}

// SaveJobEffectTx records the committed effect atomically with facts/events.
func SaveJobEffectTx(ctx context.Context, tx *sqlx.Tx, effect JobEffect) error {
	if tx == nil {
		return errors.New("store: job effect transaction is required")
	}
	if effect.JobID == "" || effect.TenantID == "" || effect.JobType == "" || len(effect.ResultJSON) == 0 {
		return errors.New("store: job effect required fields missing")
	}
	if effect.CreatedAt.IsZero() {
		effect.CreatedAt = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO job_effects(
		job_id, tenant_id, job_type, scope, fact_seq, index_version, result_json, created_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(job_id) DO UPDATE SET
			tenant_id=excluded.tenant_id,
			job_type=excluded.job_type,
			scope=excluded.scope,
			fact_seq=excluded.fact_seq,
			index_version=excluded.index_version,
			result_json=excluded.result_json`,
		effect.JobID, effect.TenantID, effect.JobType, effect.Scope, effect.FactSeq,
		effect.IndexVersion, effect.ResultJSON, effect.CreatedAt.UnixNano())
	if err != nil {
		return fmt.Errorf("store: save job effect: %w", err)
	}
	return nil
}
