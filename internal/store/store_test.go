package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/jmoiron/sqlx"
)

func TestOpenRWConfiguresWALBusyTimeoutAndQueryOnly(t *testing.T) {
	db := newTestDB(t)
	for name, handle := range map[string]*sqlx.DB{"rw": db.RW(), "ro": db.RO()} {
		var mode string
		if err := handle.Get(&mode, `PRAGMA journal_mode`); err != nil {
			t.Fatalf("%s journal_mode: %v", name, err)
		}
		if !strings.EqualFold(mode, "wal") {
			t.Errorf("%s journal_mode = %q, want wal", name, mode)
		}
		var busyTimeout int
		if err := handle.Get(&busyTimeout, `PRAGMA busy_timeout`); err != nil {
			t.Fatalf("%s busy_timeout: %v", name, err)
		}
		if busyTimeout != 5000 {
			t.Errorf("%s busy_timeout = %d, want 5000", name, busyTimeout)
		}
	}
	var queryOnly int
	if err := db.RO().Get(&queryOnly, `PRAGMA query_only`); err != nil {
		t.Fatalf("query_only: %v", err)
	}
	if queryOnly != 1 {
		t.Errorf("query_only = %d, want 1", queryOnly)
	}
}

func TestOpenRORejectsWritesAndMigrate(t *testing.T) {
	rw := newTestDB(t)
	path := rwROPath(t, rw)
	ro, err := OpenRO(path, 5000)
	if err != nil {
		t.Fatalf("OpenRO: %v", err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	if ro.RW() != nil {
		t.Fatal("read-only DB exposed RW handle")
	}
	if err := ro.Migrate(context.Background()); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Migrate error = %v, want ErrReadOnly", err)
	}
	if _, err := ro.WriteTx(context.Background()); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("WriteTx error = %v, want ErrReadOnly", err)
	}
	if _, err := ro.RO().Exec(`CREATE TABLE should_fail(id INTEGER)`); err == nil {
		t.Fatal("read-only connection accepted DDL")
	}
}

func TestOpenRODoesNotCreateMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenRO(path, 1000); err == nil {
		t.Fatal("OpenRO missing database succeeded")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing database was created: %v", err)
	}
}

func TestReadTxKeepsRequestSnapshot(t *testing.T) {
	db := newTestDB(t)
	first := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "one"))

	tx, err := db.ReadTx(context.Background())
	if err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	var before int
	if err := tx.Get(&before, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatalf("count before: %v", err)
	}
	if before != 1 {
		t.Fatalf("count before = %d, want 1", before)
	}

	second := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-2", "two"))
	if second.ID == first.ID {
		t.Fatal("distinct jobs reused id")
	}
	var during int
	if err := tx.Get(&during, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatalf("count during: %v", err)
	}
	if during != before {
		t.Fatalf("read snapshot changed within request: got %d, want %d", during, before)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit read tx: %v", err)
	}

	next, err := db.ReadTx(context.Background())
	if err != nil {
		t.Fatalf("next ReadTx: %v", err)
	}
	defer func() { _ = next.Rollback() }()
	var after int
	if err := next.Get(&after, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatalf("count after: %v", err)
	}
	if after != 2 {
		t.Fatalf("new request count = %d, want 2", after)
	}
}

func rwROPath(t *testing.T, db *DB) string {
	t.Helper()
	var path string
	if err := db.RW().QueryRow(`PRAGMA database_list`).Scan(new(int), new(string), &path); err != nil {
		t.Fatalf("database_list: %v", err)
	}
	return path
}
