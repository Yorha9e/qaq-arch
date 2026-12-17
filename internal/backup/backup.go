// Package backup creates, verifies, and restores portable QAQ backup bundles.
package backup

import (
	"context"
	"errors"
)

const schemaVersion = "1"

var (
	ErrConfirmationRequired = errors.New("backup: explicit confirmation required")
	ErrTargetExists         = errors.New("backup: restore target already exists")
	ErrTargetNotEmpty       = errors.New("backup: target directory is not empty")
	ErrVerificationFailed   = errors.New("backup: bundle verification failed")
)

// CreateOptions configures a backup bundle.
type CreateOptions struct {
	DatabasePath   string
	SnapshotRoot   string
	UploadRoot     string
	OutputDir      string
	Mode           string
	ConfirmStopped bool
}

// RestoreOptions configures a restore from a backup bundle.
type RestoreOptions struct {
	BackupDir      string
	DatabasePath   string
	SnapshotRoot   string
	UploadRoot     string
	Force          bool
	ConfirmStopped bool
}

// Report summarizes a created, verified, or restored bundle.
type Report struct {
	SchemaVersion   string `json:"schema_version"`
	Mode            string `json:"mode"`
	OutputDir       string `json:"output_dir,omitempty"`
	DatabaseSHA256  string `json:"database_sha256"`
	FileCount       int    `json:"file_count"`
	TotalBytes      int64  `json:"total_bytes"`
	ActiveSnapshots int    `json:"active_snapshots"`
	DurationMS      int64  `json:"duration_ms"`
}

// Create writes a verified bundle to OutputDir.
func Create(ctx context.Context, opts CreateOptions) (Report, error) {
	return create(ctx, opts)
}

// Verify validates a bundle without modifying it.
func Verify(ctx context.Context, backupDir string) (Report, error) {
	return verify(ctx, backupDir)
}

// Restore verifies a bundle and copies its database and artifacts to the target paths.
func Restore(ctx context.Context, opts RestoreOptions) (Report, error) {
	return restore(ctx, opts)
}
