package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

// Event 是 tenant 事件链中的一环。
type Event struct {
	TenantID string
	Seq      int64
	WallTS   int64
	Actor    string
	Payload  []byte
	PrevHash string
	Hash     string
}

// AppendEventTx 在调用方写事务内追加 tenant 事件。
// hash = SHA256(payload || 0x1f || prev_hash)，prev_hash 只从同 tenant 读取。
func AppendEventTx(ctx context.Context, tx *sqlx.Tx, tenantID, actor string, payload []byte) (Event, error) {
	if tx == nil {
		return Event{}, errors.New("store: append event: transaction required")
	}
	if strings.TrimSpace(tenantID) == "" {
		return Event{}, errors.New("store: append event: tenant_id required")
	}
	if strings.TrimSpace(actor) == "" {
		return Event{}, errors.New("store: append event: actor required")
	}
	var lastSeq int64
	prevHash := ""
	err := tx.QueryRowxContext(ctx, `SELECT seq, hash FROM events
		WHERE tenant_id=? ORDER BY seq DESC LIMIT 1`, tenantID).Scan(&lastSeq, &prevHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Event{}, fmt.Errorf("store: read event chain head: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		lastSeq = 0
		prevHash = ""
	}
	event := Event{
		TenantID: tenantID,
		Seq:      lastSeq + 1,
		WallTS:   time.Now().UnixMilli(),
		Actor:    actor,
		Payload:  append([]byte(nil), payload...),
		PrevHash: prevHash,
		Hash:     hashEvent(payload, prevHash),
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events
		(tenant_id, seq, wall_ts, actor, payload, prev_hash, hash) VALUES(?,?,?,?,?,?,?)`,
		event.TenantID, event.Seq, event.WallTS, event.Actor, event.Payload, event.PrevHash, event.Hash); err != nil {
		return Event{}, fmt.Errorf("store: append event: %w", err)
	}
	return event, nil
}

func hashEvent(payload []byte, prevHash string) string {
	h := sha256.New()
	_, _ = h.Write(payload)
	_, _ = h.Write([]byte{0x1f})
	_, _ = h.Write([]byte(prevHash))
	return hex.EncodeToString(h.Sum(nil))
}

// VerifyChain 在一致只读事务中校验单个 tenant 的完整事件链。
func VerifyChain(ctx context.Context, db *DB, tenantID string) error {
	if db == nil {
		return errors.New("store: verify chain: database required")
	}
	if strings.TrimSpace(tenantID) == "" {
		return errors.New("store: verify chain: tenant_id required")
	}
	tx, err := db.ReadTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryxContext(ctx, `SELECT tenant_id, seq, wall_ts, actor, payload, prev_hash, hash
		FROM events WHERE tenant_id=? ORDER BY seq`, tenantID)
	if err != nil {
		return fmt.Errorf("store: verify chain query: %w", err)
	}
	defer rows.Close()

	prevHash := ""
	var expectedSeq int64 = 1
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.TenantID, &event.Seq, &event.WallTS, &event.Actor,
			&event.Payload, &event.PrevHash, &event.Hash); err != nil {
			return fmt.Errorf("store: verify chain scan: %w", err)
		}
		if event.TenantID != tenantID {
			return fmt.Errorf("store: verify chain: tenant mismatch at seq=%d", event.Seq)
		}
		if event.Seq != expectedSeq {
			return fmt.Errorf("store: verify chain: seq gap at %d, want %d", event.Seq, expectedSeq)
		}
		if event.PrevHash != prevHash {
			return fmt.Errorf("store: verify chain: prev_hash mismatch at seq=%d", event.Seq)
		}
		if want := hashEvent(event.Payload, event.PrevHash); event.Hash != want {
			return fmt.Errorf("store: verify chain: hash mismatch at seq=%d", event.Seq)
		}
		prevHash = event.Hash
		expectedSeq++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: verify chain rows: %w", err)
	}
	return nil
}
