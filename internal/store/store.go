// Package store 提供 SQLite/WAL 事实存储、请求级只读事务与 worker 写事务。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

var (
	// ErrReadOnly 表示当前连接只允许读操作。
	ErrReadOnly = errors.New("store: database is read-only")
	// ErrNoRW 表示当前 DB 没有可写连接。
	ErrNoRW = errors.New("store: database has no read-write connection")
)

// DB 持有一组只读连接和可选的读写连接。
type DB struct {
	rw *sqlx.DB
	ro *sqlx.DB
}

// OpenRW 打开（必要时创建）SQLite 数据库，并同时建立只读连接。
// 写连接通过 _txlock=immediate 保证 WriteTx 使用 BEGIN IMMEDIATE。
func OpenRW(path string, busyTimeoutMS int) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: open read-write: path required")
	}
	if busyTimeoutMS < 0 {
		return nil, errors.New("store: open read-write: busy timeout must be non-negative")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve read-write path: %w", err)
	}
	rw, err := sqlx.Open("sqlite", sqliteDSN(abs, false, busyTimeoutMS))
	if err != nil {
		return nil, fmt.Errorf("store: open read-write: %w", err)
	}
	rw.SetMaxOpenConns(1)
	rw.SetMaxIdleConns(1)
	rw.SetConnMaxLifetime(0)
	if err := rw.Ping(); err != nil {
		_ = rw.Close()
		return nil, fmt.Errorf("store: ping read-write: %w", err)
	}
	var mode string
	if err := rw.Get(&mode, `PRAGMA journal_mode`); err != nil {
		_ = rw.Close()
		return nil, fmt.Errorf("store: inspect journal mode: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(mode), "wal") {
		_ = rw.Close()
		return nil, fmt.Errorf("store: journal mode = %q, want wal", mode)
	}

	ro, err := openRO(abs, busyTimeoutMS)
	if err != nil {
		_ = rw.Close()
		return nil, err
	}
	return &DB{rw: rw, ro: ro}, nil
}

// OpenRO 以 mode=ro&query_only=ON 打开既有数据库，不创建文件也不执行迁移。
func OpenRO(path string, busyTimeoutMS int) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: open read-only: path required")
	}
	if busyTimeoutMS < 0 {
		return nil, errors.New("store: open read-only: busy timeout must be non-negative")
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("store: open read-only %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve read-only path: %w", err)
	}
	ro, err := openRO(abs, busyTimeoutMS)
	if err != nil {
		return nil, err
	}
	return &DB{ro: ro}, nil
}

func openRO(abs string, busyTimeoutMS int) (*sqlx.DB, error) {
	ro, err := sqlx.Open("sqlite", sqliteDSN(abs, true, busyTimeoutMS))
	if err != nil {
		return nil, fmt.Errorf("store: open read-only: %w", err)
	}
	ro.SetMaxOpenConns(4)
	ro.SetMaxIdleConns(4)
	ro.SetConnMaxLifetime(0)
	if err := ro.Ping(); err != nil {
		_ = ro.Close()
		return nil, fmt.Errorf("store: ping read-only: %w", err)
	}
	var queryOnly int
	if err := ro.Get(&queryOnly, `PRAGMA query_only`); err != nil {
		_ = ro.Close()
		return nil, fmt.Errorf("store: inspect query_only: %w", err)
	}
	if queryOnly != 1 {
		_ = ro.Close()
		return nil, fmt.Errorf("store: query_only = %d, want 1", queryOnly)
	}
	return ro, nil
}

func sqliteDSN(abs string, readOnly bool, busyTimeoutMS int) string {
	slash := filepath.ToSlash(abs)
	u := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(slash, "/")}
	params := []string{
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeoutMS),
		"_pragma=foreign_keys(ON)",
	}
	if readOnly {
		params = append(params, "mode=ro", "_pragma=query_only(ON)")
	} else {
		params = append(params, "mode=rwc", "_pragma=journal_mode(WAL)", "_txlock=immediate")
	}
	return u.String() + "?" + strings.Join(params, "&")
}

// Migrate 在写事务中创建或升级 schema。只读 DB 不能迁移。
func (d *DB) Migrate(ctx context.Context) error {
	if d == nil || d.rw == nil {
		return ErrReadOnly
	}
	tx, err := d.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var currentVersion int
	if err := tx.GetContext(ctx, &currentVersion, `PRAGMA user_version`); err != nil {
		return fmt.Errorf("store: inspect schema version: %w", err)
	}
	if currentVersion > 8 {
		return fmt.Errorf("store: schema version %d is newer than supported version 8", currentVersion)
	}
	if err := migrateLegacyEvents(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	for _, column := range []struct {
		table string
		name  string
		ddl   string
	}{
		{table: "entries", name: "quote_prefix", ddl: `ALTER TABLE entries ADD COLUMN quote_prefix TEXT NOT NULL DEFAULT ''`},
		{table: "entries", name: "quote_suffix", ddl: `ALTER TABLE entries ADD COLUMN quote_suffix TEXT NOT NULL DEFAULT ''`},
		{table: "relations", name: "created_seq", ddl: `ALTER TABLE relations ADD COLUMN created_seq INTEGER NOT NULL DEFAULT 0`},
		{table: "jobs", name: "result", ddl: `ALTER TABLE jobs ADD COLUMN result BLOB NOT NULL DEFAULT X''`},
		{table: "jobs", name: "expected_state_version", ddl: `ALTER TABLE jobs ADD COLUMN expected_state_version INTEGER`},
		{table: "jobs", name: "expected_entry_version", ddl: `ALTER TABLE jobs ADD COLUMN expected_entry_version INTEGER`},
		{table: "jobs", name: "expected_seq", ddl: `ALTER TABLE jobs ADD COLUMN expected_seq INTEGER`},
		{table: "jobs", name: "revision", ddl: `ALTER TABLE jobs ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`},
		{table: "upload_sessions", name: "policy_id", ddl: `ALTER TABLE upload_sessions ADD COLUMN policy_id TEXT NOT NULL DEFAULT ''`},
		{table: "upload_sessions", name: "policy_version", ddl: `ALTER TABLE upload_sessions ADD COLUMN policy_version TEXT NOT NULL DEFAULT ''`},
		{table: "upload_sessions", name: "config_hash", ddl: `ALTER TABLE upload_sessions ADD COLUMN config_hash TEXT NOT NULL DEFAULT ''`},
		{table: "vectors", name: "tenant_id", ddl: `ALTER TABLE vectors ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'internal'`},
		{table: "upload_files", name: "tenant_id", ddl: `ALTER TABLE upload_files ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'internal'`},
	} {
		var count int
		if err := tx.GetContext(ctx, &count, `SELECT COUNT(*) FROM pragma_table_info('`+column.table+`') WHERE name=?`, column.name); err != nil {
			return fmt.Errorf("store: inspect %s.%s: %w", column.table, column.name, err)
		}
		if count == 0 {
			if _, err := tx.ExecContext(ctx, column.ddl); err != nil {
				return fmt.Errorf("store: add %s.%s: %w", column.table, column.name, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 8`); err != nil {
		return fmt.Errorf("store: set schema version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit migration: %w", err)
	}
	return nil
}

// ReadTx 开始请求级只读事务。第一次读取在该事务内建立一致快照。
func (d *DB) ReadTx(ctx context.Context) (*sqlx.Tx, error) {
	if d == nil || d.ro == nil {
		return nil, ErrNoRW
	}
	tx, err := d.ro.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin read transaction: %w", err)
	}
	return tx, nil
}

// WriteTx 开始 BEGIN IMMEDIATE 写事务，供 worker 串行提交事实与派生写入。
func (d *DB) WriteTx(ctx context.Context) (*sqlx.Tx, error) {
	if d == nil || d.rw == nil {
		return nil, ErrReadOnly
	}
	tx, err := d.rw.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin write transaction: %w", err)
	}
	return tx, nil
}

// RW 返回底层读写连接；只读 DB 返回 nil。
func (d *DB) RW() *sqlx.DB {
	if d == nil {
		return nil
	}
	return d.rw
}

// RO 返回底层只读连接。
func (d *DB) RO() *sqlx.DB {
	if d == nil {
		return nil
	}
	return d.ro
}

// Close 关闭所有连接。
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	var first error
	if d.ro != nil {
		if err := d.ro.Close(); err != nil {
			first = err
		}
	}
	if d.rw != nil {
		if err := d.rw.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// IsNoRows 便于调用方统一识别 sql.ErrNoRows。
func IsNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }
