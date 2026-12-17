package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jmoiron/sqlx"
)

// OpsTenantID is the dedicated tenant chain for operational audit events.
// Operational events never append to a business tenant's event chain.
const OpsTenantID = "qaq-ops"

// OpsAuditSchemaVersion is the payload schema version for operational events.
const OpsAuditSchemaVersion = "1"

// OpsAuditEvent is the stable JSON payload stored in the qaq-ops event chain.
type OpsAuditEvent struct {
	SchemaVersion string         `json:"schema_version"`
	Event         string         `json:"event"`
	Actor         string         `json:"actor"`
	RequestID     string         `json:"request_id,omitempty"`
	Details       map[string]any `json:"details"`
}

// AppendOpsEventTx appends an operational event in the caller's transaction.
// It deliberately uses the existing events hash chain and does not write outbox
// records or fabricate job IDs.
func AppendOpsEventTx(ctx context.Context, tx *sqlx.Tx, event, actor, requestID string, details map[string]any) (Event, error) {
	if strings.TrimSpace(event) == "" {
		return Event{}, errors.New("store: append ops event: event required")
	}
	if strings.TrimSpace(actor) == "" {
		return Event{}, errors.New("store: append ops event: actor required")
	}
	if details == nil {
		details = map[string]any{}
	}
	payload, err := json.Marshal(OpsAuditEvent{
		SchemaVersion: OpsAuditSchemaVersion,
		Event:         event,
		Actor:         actor,
		RequestID:     requestID,
		Details:       details,
	})
	if err != nil {
		return Event{}, fmt.Errorf("store: encode ops event: %w", err)
	}
	opsEvent, err := AppendEventTx(ctx, tx, OpsTenantID, actor, payload)
	if err != nil {
		return Event{}, fmt.Errorf("store: append ops event: %w", err)
	}
	return opsEvent, nil
}
