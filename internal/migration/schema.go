package migration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"math"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/jmoiron/sqlx"
)

type tableSpec struct {
	name            string
	columns         []string
	keys            []string
	optionalSource  map[string]string
	deriveSourceRef bool
}

var migratedTables = []tableSpec{
	{
		name: "entries",
		columns: []string{
			"id", "tenant_id", "content_hash", "path", "section", "block_idx",
			"quote_prefix", "quote_suffix", "text", "scope", "project_id", "status",
			"source_type", "source_file_hash", "version", "supersedes_id", "source_ref",
			"created_seq", "updated_seq",
		},
		keys: []string{"id"},
		optionalSource: map[string]string{
			"quote_prefix": "''",
			"quote_suffix": "''",
		},
		deriveSourceRef: true,
	},
	{
		name:    "chunks",
		columns: []string{"chunk_id", "tenant_id", "text", "entry_ids", "project_id", "scope", "status"},
		keys:    []string{"chunk_id"},
	},
	{
		name:    "vectors",
		columns: []string{"chunk_id", "tenant_id", "embedding", "dim"},
		keys:    []string{"chunk_id"},
	},
	{
		name:    "relations",
		columns: []string{"tenant_id", "from_id", "relation", "to_id", "created_seq"},
		keys:    []string{"from_id", "relation", "to_id"},
		optionalSource: map[string]string{
			"created_seq": "0",
		},
	},
	{
		name:    "events",
		columns: []string{"tenant_id", "seq", "wall_ts", "actor", "payload", "prev_hash", "hash"},
		keys:    []string{"seq"},
	},
	{
		name:    "projects",
		columns: []string{"id", "tenant_id", "name", "scope"},
		keys:    []string{"id"},
	},
	{
		name:    "gov_manifest",
		columns: []string{"tenant_id", "manifest_key", "project_id", "doc_id", "head_commit", "schema_version", "body", "updated_at"},
		keys:    []string{"manifest_key"},
	},
	{
		name:    "feedback_idempotency",
		columns: []string{"tenant_id", "scope", "key", "seq"},
		keys:    []string{"scope", "key"},
	},
}

var migrationStateColumns = []string{
	"id", "stage", "tenant_id", "project_id", "scope", "batch_id", "last_cursor",
	"rows_done", "checksum", "status", "error", "started_at", "updated_at",
}

type sourceTable struct {
	exists     bool
	columns    map[string]struct{}
	projection []string
}

func validateTargetSchema(ctx context.Context, database *store.DB) error {
	version, err := readSchemaVersion(ctx, database)
	if err != nil {
		return err
	}
	if version != 8 {
		return fmt.Errorf("migration: target schema version = %d, want 8; run expand first", version)
	}
	for _, spec := range migratedTables {
		columns, exists, err := tableColumns(ctx, database.RO(), spec.name)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("migration: target table %s is missing; run expand first", spec.name)
		}
		if err := requireColumns(spec.name, columns, spec.columns); err != nil {
			return fmt.Errorf("migration: invalid target schema: %w", err)
		}
	}
	columns, exists, err := tableColumns(ctx, database.RO(), "migration_state")
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("migration: target table migration_state is missing; run expand first")
	}
	if err := requireColumns("migration_state", columns, migrationStateColumns); err != nil {
		return fmt.Errorf("migration: invalid target schema: %w", err)
	}
	return nil
}

func tableColumns(ctx context.Context, database *sqlx.DB, table string) (map[string]struct{}, bool, error) {
	var count int
	if err := database.GetContext(ctx, &count, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table); err != nil {
		return nil, false, fmt.Errorf("migration: inspect table %s: %w", table, err)
	}
	if count == 0 {
		return nil, false, nil
	}
	rows, err := database.QueryxContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, true, fmt.Errorf("migration: inspect columns for %s: %w", table, err)
	}
	defer rows.Close()
	columns := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, true, fmt.Errorf("migration: scan column for %s: %w", table, err)
		}
		columns[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, true, fmt.Errorf("migration: columns for %s: %w", table, err)
	}
	return columns, true, nil
}

func requireColumns(table string, actual map[string]struct{}, required []string) error {
	for _, column := range required {
		if _, ok := actual[column]; !ok {
			return fmt.Errorf("table %s is missing column %s", table, column)
		}
	}
	return nil
}

func inspectSourceTables(ctx context.Context, tx *sqlx.Tx) (map[string]sourceTable, error) {
	result := make(map[string]sourceTable, len(migratedTables))
	for _, spec := range migratedTables {
		var count int
		if err := tx.GetContext(ctx, &count, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, spec.name); err != nil {
			return nil, fmt.Errorf("migration: inspect source table %s: %w", spec.name, err)
		}
		if count == 0 {
			result[spec.name] = sourceTable{exists: false}
			continue
		}
		rows, err := tx.QueryxContext(ctx, `SELECT name FROM pragma_table_info(?)`, spec.name)
		if err != nil {
			return nil, fmt.Errorf("migration: inspect source columns for %s: %w", spec.name, err)
		}
		columns := make(map[string]struct{})
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("migration: scan source column for %s: %w", spec.name, err)
			}
			columns[name] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("migration: source columns for %s: %w", spec.name, err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("migration: close source columns for %s: %w", spec.name, err)
		}
		projection, err := sourceProjection(spec, columns)
		if err != nil {
			return nil, err
		}
		result[spec.name] = sourceTable{exists: true, columns: columns, projection: projection}
	}

	return result, nil
}

func sourceProjection(spec tableSpec, columns map[string]struct{}) ([]string, error) {
	allowed := make(map[string]struct{}, len(spec.columns)+2)
	for _, column := range spec.columns {
		if column != "source_ref" {
			allowed[column] = struct{}{}
		}
	}
	for column := range spec.optionalSource {
		allowed[column] = struct{}{}
	}
	allowed["tenant_id"] = struct{}{}
	if spec.name == "entries" {
		allowed["source_ref"] = struct{}{}
	}
	for column := range columns {
		if _, ok := allowed[column]; !ok {
			return nil, fmt.Errorf("migration: source table %s has unsupported column %s", spec.name, column)
		}
	}

	projection := make([]string, 0, len(spec.columns))
	for _, column := range spec.columns {
		switch {
		case column == "tenant_id":
			projection = append(projection, "?")
		case column == "source_ref" && spec.deriveSourceRef:
			if _, ok := columns[column]; ok {
				projection = append(projection, quoteIdentifier(column))
			} else {
				projection = append(projection, quoteIdentifier("path")+` || '#' || `+quoteIdentifier("section")+` || '~' || CAST(`+quoteIdentifier("block_idx")+` AS TEXT)`)
			}
		default:
			if _, ok := columns[column]; ok {
				projection = append(projection, quoteIdentifier(column))
				continue
			}
			if defaultValue, ok := spec.optionalSource[column]; ok {
				projection = append(projection, defaultValue)
				continue
			}
			return nil, fmt.Errorf("migration: source table %s is missing required column %s", spec.name, column)
		}
	}
	return projection, nil
}

func targetProjection(spec tableSpec) []string {
	projection := make([]string, 0, len(spec.columns))
	for _, column := range spec.columns {
		projection = append(projection, quoteIdentifier(column))
	}
	return projection
}

func quoteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}

type queryer interface {
	QueryxContext(context.Context, string, ...any) (*sqlx.Rows, error)
}

type tableStats struct {
	count    int64
	checksum string
}

func statsForSource(ctx context.Context, tx *sqlx.Tx, spec tableSpec, source sourceTable, tenantID string) (tableStats, error) {
	where, args := sourceTenantFilter(source, tenantID)
	return scanStats(ctx, tx, spec, source.projection, args, where)
}

func sourceTenantFilter(source sourceTable, tenantID string) (string, []any) {
	args := []any{tenantID}
	if _, ok := source.columns["tenant_id"]; ok {
		return ` WHERE COALESCE(NULLIF(` + quoteIdentifier("tenant_id") + `, ''), 'internal')=?`, append(args, tenantID)
	}
	return "", args
}

func statsForTarget(ctx context.Context, database *store.DB, spec tableSpec, tenantID string) (tableStats, error) {
	return scanStats(ctx, database.RO(), spec, targetProjection(spec), []any{tenantID}, ` WHERE `+quoteIdentifier("tenant_id")+`=?`)
}

func scanStats(ctx context.Context, query queryer, spec tableSpec, projection []string, args []any, where string) (tableStats, error) {
	queryText := `SELECT ` + strings.Join(projection, ", ") + ` FROM ` + quoteIdentifier(spec.name) + where
	if len(spec.keys) > 0 {
		ordered := make([]string, 0, len(spec.keys))
		for _, key := range spec.keys {
			ordered = append(ordered, quoteIdentifier(key))
		}
		queryText += ` ORDER BY ` + strings.Join(ordered, ", ")
	}
	rows, err := query.QueryxContext(ctx, queryText, args...)
	if err != nil {
		return tableStats{}, fmt.Errorf("migration: checksum query %s: %w", spec.name, err)
	}
	defer rows.Close()

	digest := newTableHash(spec)
	var count int64
	for rows.Next() {
		values := make([]any, len(spec.columns))
		if err := rows.Scan(valueDestinations(values)...); err != nil {
			return tableStats{}, fmt.Errorf("migration: checksum scan %s: %w", spec.name, err)
		}
		if err := hashValueRow(digest, values); err != nil {
			return tableStats{}, fmt.Errorf("migration: checksum encode %s: %w", spec.name, err)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return tableStats{}, fmt.Errorf("migration: checksum rows %s: %w", spec.name, err)
	}
	return tableStats{count: count, checksum: finishTableHash(digest, count)}, nil
}

func newTableHash(spec tableSpec) hash.Hash {
	digest := sha256.New()
	writeHashString(digest, "qaq-migration-table-v1")
	writeHashString(digest, spec.name)
	writeHashUint64(digest, uint64(len(spec.columns)))
	for _, column := range spec.columns {
		writeHashString(digest, column)
	}
	return digest
}

func finishTableHash(digest hash.Hash, count int64) string {
	writeHashUint64(digest, uint64(count))
	return hex.EncodeToString(digest.Sum(nil))
}

func hashValueRow(digest hash.Hash, values []any) error {
	for _, value := range values {
		encoded, err := canonicalValue(value)
		if err != nil {
			return err
		}
		writeHashBytes(digest, encoded)
	}
	return nil
}

func canonicalValue(value any) ([]byte, error) {
	buffer := make([]byte, 0, 32)
	switch typed := value.(type) {
	case nil:
		return append(buffer, 'n'), nil
	case string:
		buffer = append(buffer, 's')
		return appendHashBytes(buffer, []byte(typed)), nil
	case []byte:
		buffer = append(buffer, 'b')
		return appendHashBytes(buffer, typed), nil
	case int:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case int8:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case int16:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case int32:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case int64:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, typed), nil
	case uint:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case uint8:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case uint16:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case uint32:
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case uint64:
		if typed > math.MaxInt64 {
			return nil, fmt.Errorf("unsigned integer %d overflows int64", typed)
		}
		buffer = append(buffer, 'i')
		return appendHashInt64(buffer, int64(typed)), nil
	case float32:
		buffer = append(buffer, 'f')
		return appendHashUint64(buffer, math.Float64bits(float64(typed))), nil
	case float64:
		buffer = append(buffer, 'f')
		return appendHashUint64(buffer, math.Float64bits(typed)), nil
	case bool:
		buffer = append(buffer, 'i')
		if typed {
			return appendHashInt64(buffer, 1), nil
		}
		return appendHashInt64(buffer, 0), nil
	case time.Time:
		buffer = append(buffer, 't')
		return appendHashBytes(buffer, []byte(typed.UTC().Format(time.RFC3339Nano))), nil
	default:
		return nil, fmt.Errorf("unsupported value type %T", value)
	}
}

func appendHashInt64(buffer []byte, value int64) []byte {
	return appendHashUint64(buffer, uint64(value))
}

func appendHashUint64(buffer []byte, value uint64) []byte {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], value)
	return append(buffer, encoded[:]...)
}

func appendHashBytes(buffer, value []byte) []byte {
	buffer = appendHashUint64(buffer, uint64(len(value)))
	return append(buffer, value...)
}

func writeHashString(digest hash.Hash, value string) {
	writeHashBytes(digest, []byte(value))
}

func writeHashBytes(digest hash.Hash, value []byte) {
	_, _ = digest.Write(appendHashUint64(nil, uint64(len(value))))
	_, _ = digest.Write(value)
}

func writeHashUint64(digest hash.Hash, value uint64) {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], value)
	_, _ = digest.Write(encoded[:])
}

func valueDestinations(values []any) []any {
	destinations := make([]any, len(values))
	for index := range values {
		destinations[index] = &values[index]
	}
	return destinations
}

func equalValueRows(spec tableSpec, left, right []any) (bool, string, error) {
	if len(left) != len(right) {
		return false, "", errors.New("column count mismatch")
	}
	for index := range left {
		leftValue, err := canonicalValue(left[index])
		if err != nil {
			return false, "", err
		}
		rightValue, err := canonicalValue(right[index])
		if err != nil {
			return false, "", err
		}
		if string(leftValue) != string(rightValue) {
			return false, spec.columns[index], nil
		}
	}
	return true, "", nil
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
