package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

// OutboxEvent 是与事实/job 状态同一事务发布的待投递消息。
type OutboxEvent struct {
	ID        string
	TenantID  string
	JobID     string
	Topic     string
	Payload   []byte
	CreatedAt time.Time
}

// AppendOutboxTx 在调用方写事务内写入 outbox。
func AppendOutboxTx(ctx context.Context, tx *sqlx.Tx, tenantID, jobID, topic string, payload []byte) (OutboxEvent, error) {
	if tx == nil {
		return OutboxEvent{}, errors.New("store: append outbox: transaction required")
	}
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(jobID) == "" || strings.TrimSpace(topic) == "" {
		return OutboxEvent{}, errors.New("store: append outbox: tenant_id, job_id and topic are required")
	}
	id, err := randomID("out_")
	if err != nil {
		return OutboxEvent{}, err
	}
	now := time.Now().UTC()
	event := OutboxEvent{
		ID: id, TenantID: tenantID, JobID: jobID, Topic: topic,
		Payload: append([]byte(nil), payload...), CreatedAt: now,
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO outbox
		(id, tenant_id, job_id, topic, payload, created_at) VALUES(?,?,?,?,?,?)`,
		event.ID, event.TenantID, event.JobID, event.Topic, event.Payload, event.CreatedAt.UnixNano()); err != nil {
		return OutboxEvent{}, fmt.Errorf("store: append outbox: %w", err)
	}
	return event, nil
}
