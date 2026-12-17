package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type restorePaths struct {
	backupDir    string
	databasePath string
	snapshotRoot string
	uploadRoot   string
}

func restore(ctx context.Context, opts RestoreOptions) (Report, error) {
	started := time.Now()
	manifest, report, err := verifyBundle(ctx, opts.BackupDir)
	if err != nil {
		return Report{}, err
	}
	paths, err := resolveRestorePaths(opts)
	if err != nil {
		return Report{}, err
	}
	if err := preflightRestore(ctx, paths, manifest, opts.Force, opts.ConfirmStopped); err != nil {
		return Report{}, err
	}

	if err := ensureDirectory(paths.snapshotRoot); err != nil {
		return Report{}, fmt.Errorf("backup: prepare snapshot root: %w", err)
	}
	if err := ensureDirectory(paths.uploadRoot); err != nil {
		return Report{}, fmt.Errorf("backup: prepare upload root: %w", err)
	}
	for _, file := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		source, err := secureBundlePath(paths.backupDir, file.Path)
		if err != nil {
			return Report{}, fmt.Errorf("backup: restore source %q: %w", file.Path, err)
		}
		destination := restoreDestination(paths, file.Path)
		if _, err := copyFile(ctx, source, destination, file.SHA256, opts.Force); err != nil {
			return Report{}, fmt.Errorf("backup: restore %q: %w", file.Path, err)
		}
	}

	if err := ensureDirectory(filepath.Dir(paths.databasePath)); err != nil {
		return Report{}, fmt.Errorf("backup: prepare database directory: %w", err)
	}
	sourceDB, err := secureBundlePath(paths.backupDir, databaseFileName)
	if err != nil {
		return Report{}, fmt.Errorf("backup: restore database source: %w", err)
	}
	_, tempDB, err := stageFile(ctx, sourceDB, filepath.Dir(paths.databasePath), manifest.Database.SHA256)
	if err != nil {
		return Report{}, fmt.Errorf("backup: stage restored database: %w", err)
	}
	if opts.Force {
		if err := removeDatabaseSidecars(paths.databasePath); err != nil {
			_ = os.Remove(tempDB)
			return Report{}, err
		}
	}
	if err := publishFile(tempDB, paths.databasePath, opts.Force); err != nil {
		_ = os.Remove(tempDB)
		return Report{}, err
	}

	db, err := openIntegrityDB(ctx, paths.databasePath)
	if err != nil {
		return Report{}, fmt.Errorf("backup: restored database integrity: %w", err)
	}
	defer func() { _ = db.Close() }()
	var activeCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM active_snapshots`).Scan(&activeCount); err != nil {
		return Report{}, fmt.Errorf("backup: read restored active snapshots: %w", err)
	}
	if activeCount != len(manifest.ActiveSnapshots) {
		return Report{}, fmt.Errorf("backup: restored active snapshot count = %d, want %d", activeCount, len(manifest.ActiveSnapshots))
	}
	rows, err := db.QueryContext(ctx, `SELECT a.tenant_id, a.index_version, m.index_version
		FROM active_snapshots a
		JOIN snapshot_manifests m
		  ON m.tenant_id=a.tenant_id AND m.index_version=a.index_version
		ORDER BY a.tenant_id`)
	if err != nil {
		return Report{}, fmt.Errorf("backup: read restored active snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()
	seen := 0
	for rows.Next() {
		var tenantID, activeIndex, manifestIndex string
		if err := rows.Scan(&tenantID, &activeIndex, &manifestIndex); err != nil {
			return Report{}, err
		}
		if activeIndex != manifestIndex {
			return Report{}, fmt.Errorf("backup: restored active snapshot %q does not match its manifest", tenantID)
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return Report{}, err
	}
	if seen != activeCount {
		return Report{}, fmt.Errorf("backup: restored active snapshot join count = %d, want %d", seen, activeCount)
	}

	report.DurationMS = time.Since(started).Milliseconds()
	return report, nil
}

func resolveRestorePaths(opts RestoreOptions) (restorePaths, error) {
	var paths restorePaths
	var err error
	paths.backupDir, err = requiredAbsolutePath("backup directory", opts.BackupDir)
	if err != nil {
		return restorePaths{}, err
	}
	paths.databasePath, err = requiredAbsolutePath("database path", opts.DatabasePath)
	if err != nil {
		return restorePaths{}, err
	}
	paths.snapshotRoot, err = requiredAbsolutePath("snapshot root", opts.SnapshotRoot)
	if err != nil {
		return restorePaths{}, err
	}
	paths.uploadRoot, err = requiredAbsolutePath("upload root", opts.UploadRoot)
	if err != nil {
		return restorePaths{}, err
	}
	if pathsOverlap(paths.snapshotRoot, paths.uploadRoot) {
		return restorePaths{}, errors.New("backup: snapshot and upload roots must not overlap")
	}
	if pathWithinRoot(paths.snapshotRoot, paths.databasePath) || pathWithinRoot(paths.uploadRoot, paths.databasePath) {
		return restorePaths{}, errors.New("backup: database must not be inside an artifact root")
	}
	if pathWithinRoot(paths.backupDir, paths.databasePath) {
		return restorePaths{}, errors.New("backup: restored database must not be inside the backup bundle")
	}
	if pathWithinRoot(paths.snapshotRoot, paths.backupDir) || pathWithinRoot(paths.uploadRoot, paths.backupDir) {
		return restorePaths{}, errors.New("backup: backup bundle must not be inside a restore artifact root")
	}
	return paths, nil
}

func preflightRestore(ctx context.Context, paths restorePaths, manifest backupManifest, force, confirmStopped bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, root := range []string{paths.snapshotRoot, paths.uploadRoot} {
		if err := validateNoSymlinkComponents(root); err != nil {
			return fmt.Errorf("backup: restore root: %w", err)
		}
		info, err := os.Lstat(root)
		if isNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("backup: restore root: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("backup: restore root %s is not a real directory", root)
		}
		if !force {
			empty, err := directoryEmpty(root)
			if err != nil {
				return err
			}
			if !empty {
				return fmt.Errorf("%w: %s; use Force=true to overwrite bundle files", ErrTargetNotEmpty, root)
			}
		}
	}

	if err := validateNoSymlinkComponents(paths.databasePath); err != nil {
		return fmt.Errorf("backup: restore database: %w", err)
	}
	databaseInfo, err := os.Lstat(paths.databasePath)
	databaseExists := err == nil
	if err != nil && !isNotExist(err) {
		return fmt.Errorf("backup: restore database: %w", err)
	}
	if databaseExists {
		if databaseInfo.Mode()&os.ModeSymlink != 0 || !databaseInfo.Mode().IsRegular() {
			return fmt.Errorf("backup: restore database %s is not a regular file", paths.databasePath)
		}
		if !force {
			return fmt.Errorf("%w: %s; use Force=true to overwrite it", ErrTargetExists, paths.databasePath)
		}
		if !confirmStopped {
			return fmt.Errorf("%w: restore over an existing database requires ConfirmStopped=true", ErrConfirmationRequired)
		}
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := paths.databasePath + suffix
		info, err := os.Lstat(sidecar)
		if isNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("backup: inspect restore database sidecar: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("backup: restore database sidecar %s is not a regular file", sidecar)
		}
		if !force {
			return fmt.Errorf("%w: %s; use Force=true to overwrite the database", ErrTargetExists, sidecar)
		}
		if !confirmStopped {
			return fmt.Errorf("%w: restore over database sidecars requires ConfirmStopped=true", ErrConfirmationRequired)
		}
	}

	for _, file := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		destination := restoreDestination(paths, file.Path)
		if err := validateNoSymlinkComponents(destination); err != nil {
			return fmt.Errorf("backup: restore %q: %w", file.Path, err)
		}
		info, err := os.Lstat(destination)
		if isNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("backup: restore %q: %w", file.Path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("backup: restore destination %q is not a regular file", file.Path)
		}
		if !force {
			return fmt.Errorf("%w: %q; use Force=true to overwrite bundle files", ErrTargetExists, file.Path)
		}
	}
	return nil
}

func restoreDestination(paths restorePaths, bundlePath string) string {
	if strings.HasPrefix(bundlePath, "snapshots/") {
		relative := strings.TrimPrefix(bundlePath, "snapshots/")
		return filepath.Join(paths.snapshotRoot, filepath.FromSlash(relative))
	}
	relative := strings.TrimPrefix(bundlePath, "uploads/")
	return filepath.Join(paths.uploadRoot, filepath.FromSlash(relative))
}

func removeDatabaseSidecars(databasePath string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := databasePath + suffix
		if err := os.Remove(sidecar); err != nil && !isNotExist(err) {
			return fmt.Errorf("backup: remove stale database sidecar %s: %w", sidecar, err)
		}
	}
	return nil
}
