package observability

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FileSize returns the size of a regular file. Missing optional files count as zero.
func FileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("observability: stat file %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("observability: file size %q: not a regular file", path)
	}
	return info.Size(), nil
}

// DirectorySize returns the total size of regular files below root without
// following symlinks. Missing optional directories count as zero.
func DirectorySize(root string) (int64, error) {
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("observability: stat directory %q: %w", root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, nil
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("observability: directory size %q: not a directory", root)
	}

	var total int64
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("observability: walk directory %q: %w", root, err)
	}
	return total, nil
}

// SampleStorage updates the fixed-cardinality storage gauges from filesystem
// metadata. It never reads file contents.
func (t *Telemetry) SampleStorage(databasePath, snapshotRoot, uploadRoot string) error {
	if t == nil || t.metrics == nil {
		return nil
	}
	sqliteSize, err := FileSize(databasePath)
	if err != nil {
		return err
	}
	walPath := ""
	if databasePath != "" {
		walPath = databasePath + "-wal"
	}
	walSize, err := FileSize(walPath)
	if err != nil {
		return err
	}
	artifactSize, err := DirectorySize(snapshotRoot)
	if err != nil {
		return err
	}
	uploadSize, err := DirectorySize(uploadRoot)
	if err != nil {
		return err
	}

	t.SetStorageBytes("sqlite", float64(sqliteSize))
	t.SetStorageBytes("wal", float64(walSize))
	t.SetStorageBytes("artifacts", float64(artifactSize))
	t.SetStorageBytes("uploads", float64(uploadSize))
	t.SetWALBytes(float64(walSize))
	return nil
}
