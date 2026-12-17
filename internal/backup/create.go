package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/store"
)

const (
	modeOnline  = "online"
	modeOffline = "offline"
)

type createPaths struct {
	databasePath string
	snapshotRoot string
	uploadRoot   string
	outputDir    string
}

func create(ctx context.Context, opts CreateOptions) (Report, error) {
	started := time.Now()
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode != modeOnline && mode != modeOffline {
		return Report{}, fmt.Errorf("backup: mode = %q, want online or offline", opts.Mode)
	}
	if mode == modeOffline && !opts.ConfirmStopped {
		return Report{}, fmt.Errorf("%w: offline mode requires ConfirmStopped=true", ErrConfirmationRequired)
	}
	paths, err := resolveCreatePaths(opts)
	if err != nil {
		return Report{}, err
	}

	empty, err := directoryEmpty(paths.outputDir)
	if err != nil {
		return Report{}, fmt.Errorf("backup: output directory: %w", err)
	}
	if !empty {
		return Report{}, fmt.Errorf("%w: %s", ErrTargetNotEmpty, paths.outputDir)
	}
	if err := ensureDirectory(filepath.Dir(paths.outputDir)); err != nil {
		return Report{}, fmt.Errorf("backup: prepare output parent: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(paths.outputDir), "."+filepath.Base(paths.outputDir)+".tmp-*")
	if err != nil {
		return Report{}, fmt.Errorf("backup: create staging directory: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(staging)
		}
	}()

	if err := ensureDirectory(filepath.Join(staging, "snapshots")); err != nil {
		return Report{}, err
	}
	if err := ensureDirectory(filepath.Join(staging, "uploads")); err != nil {
		return Report{}, err
	}

	databasePath := filepath.Join(staging, databaseFileName)
	var database manifestFile
	if mode == modeOnline {
		database, err = vacuumDatabaseInto(ctx, paths.databasePath, databasePath)
	} else {
		database, err = checkpointAndCopyDatabase(ctx, paths.databasePath, databasePath)
	}
	if err != nil {
		return Report{}, err
	}
	database.Path = databaseFileName

	snapshotFiles, err := copyArtifactTree(ctx, paths.snapshotRoot, staging, "snapshots")
	if err != nil {
		return Report{}, fmt.Errorf("backup: copy snapshots: %w", err)
	}
	uploadFiles, err := copyArtifactTree(ctx, paths.uploadRoot, staging, "uploads")
	if err != nil {
		return Report{}, fmt.Errorf("backup: copy uploads: %w", err)
	}
	files := append(snapshotFiles, uploadFiles...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	fileIndex := make(map[string]manifestFile, len(files))
	totalBytes := database.Size
	for _, file := range files {
		fileIndex[pathKey(file.Path)] = file
		totalBytes += file.Size
	}

	activeSnapshots, err := collectActiveSnapshots(ctx, databasePath, paths.snapshotRoot, fileIndex)
	if err != nil {
		return Report{}, fmt.Errorf("backup: collect active snapshots: %w", err)
	}
	referenceDB, err := openImmutableDB(databasePath)
	if err != nil {
		return Report{}, fmt.Errorf("backup: open database for artifact reference check: %w", err)
	}
	referenceErr := verifyArtifactReferences(ctx, referenceDB, paths.snapshotRoot, paths.uploadRoot, fileIndex)
	closeErr := referenceDB.Close()
	if referenceErr != nil {
		return Report{}, fmt.Errorf("backup: artifact references: %w", referenceErr)
	}
	if closeErr != nil {
		return Report{}, fmt.Errorf("backup: close artifact reference check: %w", closeErr)
	}
	manifest := backupManifest{
		SchemaVersion:   schemaVersion,
		CreatedAt:       time.Now().UTC(),
		Mode:            mode,
		Database:        manifestDatabase{Path: database.Path, Size: database.Size, SHA256: database.SHA256},
		Files:           files,
		ActiveSnapshots: activeSnapshots,
		TotalBytes:      totalBytes,
	}
	if err := writeManifest(staging, manifest); err != nil {
		return Report{}, err
	}
	_, report, err := verifyBundle(ctx, staging)
	if err != nil {
		return Report{}, fmt.Errorf("backup: verify created bundle: %w", err)
	}
	if err := publishStagingDirectory(staging, paths.outputDir); err != nil {
		return Report{}, err
	}
	published = true
	report.OutputDir = paths.outputDir
	report.DurationMS = time.Since(started).Milliseconds()
	return report, nil
}

func resolveCreatePaths(opts CreateOptions) (createPaths, error) {
	var paths createPaths
	var err error
	paths.databasePath, err = requiredAbsolutePath("database path", opts.DatabasePath)
	if err != nil {
		return createPaths{}, err
	}
	paths.snapshotRoot, err = requiredAbsolutePath("snapshot root", opts.SnapshotRoot)
	if err != nil {
		return createPaths{}, err
	}
	paths.uploadRoot, err = requiredAbsolutePath("upload root", opts.UploadRoot)
	if err != nil {
		return createPaths{}, err
	}
	paths.outputDir, err = requiredAbsolutePath("output directory", opts.OutputDir)
	if err != nil {
		return createPaths{}, err
	}
	if err := validateNoSymlinkComponents(paths.databasePath); err != nil {
		return createPaths{}, fmt.Errorf("backup: database path: %w", err)
	}
	if _, err := lstatRegular(paths.databasePath); err != nil {
		return createPaths{}, fmt.Errorf("backup: database path: %w", err)
	}
	if err := validateDatabaseSidecars(paths.databasePath); err != nil {
		return createPaths{}, err
	}
	if err := validateOptionalDirNoSymlink(paths.snapshotRoot); err != nil {
		return createPaths{}, fmt.Errorf("backup: snapshot root: %w", err)
	}
	if err := validateOptionalDirNoSymlink(paths.uploadRoot); err != nil {
		return createPaths{}, fmt.Errorf("backup: upload root: %w", err)
	}
	if pathsOverlap(paths.snapshotRoot, paths.uploadRoot) {
		return createPaths{}, errors.New("backup: snapshot and upload roots must not overlap")
	}
	if pathWithinRoot(paths.snapshotRoot, paths.databasePath) || pathWithinRoot(paths.uploadRoot, paths.databasePath) {
		return createPaths{}, errors.New("backup: database must not be inside an artifact root")
	}
	if pathWithinRoot(paths.snapshotRoot, paths.outputDir) || pathWithinRoot(paths.uploadRoot, paths.outputDir) {
		return createPaths{}, errors.New("backup: output directory must not be inside an artifact root")
	}
	return paths, nil
}

func requiredAbsolutePath(field, value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("backup: %s is required", field)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("backup: resolve %s: %w", field, err)
	}
	return filepath.Clean(absolute), nil
}

func validateDatabaseSidecars(databasePath string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		filename := databasePath + suffix
		info, err := os.Lstat(filename)
		if isNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("backup: inspect database sidecar %s: %w", filename, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("backup: database sidecar %s is not a regular file", filename)
		}
	}
	return nil
}

func vacuumDatabaseInto(ctx context.Context, source, destination string) (manifestFile, error) {
	db, err := store.OpenRW(source, 5000)
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: open source database: %w", err)
	}
	_, execErr := db.RW().ExecContext(ctx, "VACUUM INTO ?", destination)
	closeErr := db.Close()
	if execErr != nil {
		return manifestFile{}, fmt.Errorf("backup: VACUUM INTO: %w", execErr)
	}
	if closeErr != nil {
		return manifestFile{}, fmt.Errorf("backup: close source database: %w", closeErr)
	}
	if err := ensureWALMode(ctx, destination); err != nil {
		return manifestFile{}, err
	}
	info, err := lstatRegular(destination)
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: inspect vacuumed database: %w", err)
	}
	checksum, _, err := hashFile(ctx, destination, info.Size())
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: hash vacuumed database: %w", err)
	}
	return manifestFile{Size: info.Size(), SHA256: checksum}, nil
}

func ensureWALMode(ctx context.Context, path string) error {
	db, err := store.OpenRW(path, 5000)
	if err != nil {
		return fmt.Errorf("backup: set WAL mode: %w", err)
	}
	var mode string
	queryErr := db.RW().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode)
	if queryErr == nil && !strings.EqualFold(mode, "wal") {
		queryErr = fmt.Errorf("journal_mode = %q, want wal", mode)
	}
	if queryErr == nil {
		_, queryErr = db.RW().ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	closeErr := db.Close()
	if queryErr != nil {
		return fmt.Errorf("backup: set WAL mode: %w", queryErr)
	}
	if closeErr != nil {
		return fmt.Errorf("backup: close WAL database: %w", closeErr)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !isNotExist(err) {
			return fmt.Errorf("backup: remove staged database sidecar: %w", err)
		}
	}
	return nil
}

func checkpointAndCopyDatabase(ctx context.Context, source, destination string) (manifestFile, error) {
	db, err := store.OpenRW(source, 5000)
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: open source database: %w", err)
	}
	var busy, logFrames, checkpointedFrames int
	queryErr := db.RW().QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointedFrames)
	closeErr := db.Close()
	if queryErr != nil {
		return manifestFile{}, fmt.Errorf("backup: checkpoint source database: %w", queryErr)
	}
	if closeErr != nil {
		return manifestFile{}, fmt.Errorf("backup: close source database: %w", closeErr)
	}
	if busy != 0 {
		return manifestFile{}, fmt.Errorf("backup: checkpoint busy=%d", busy)
	}
	if logFrames > 0 && logFrames != checkpointedFrames {
		return manifestFile{}, fmt.Errorf("backup: checkpoint copied %d of %d WAL frames", checkpointedFrames, logFrames)
	}
	_, err = copyFile(ctx, source, destination, "", false)
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: copy checkpointed database: %w", err)
	}
	if err := ensureWALMode(ctx, destination); err != nil {
		return manifestFile{}, err
	}
	info, err := lstatRegular(destination)
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: inspect checkpointed database: %w", err)
	}
	checksum, _, err := hashFile(ctx, destination, info.Size())
	if err != nil {
		return manifestFile{}, fmt.Errorf("backup: hash checkpointed database: %w", err)
	}
	return manifestFile{Size: info.Size(), SHA256: checksum}, nil
}

func copyArtifactTree(ctx context.Context, sourceRoot, stagingRoot, prefix string) ([]manifestFile, error) {
	files := make([]manifestFile, 0)
	if _, err := os.Lstat(sourceRoot); isNotExist(err) {
		return files, nil
	}
	err := filepath.WalkDir(sourceRoot, func(filename string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", filename)
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", filename)
		}
		if isWorkerTempFile(entry.Name()) {
			return nil
		}
		relative, err := filepath.Rel(sourceRoot, filename)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if err := validateBundlePath(relative); err != nil {
			return fmt.Errorf("%s: %w", filename, err)
		}
		bundlePath := prefix + "/" + relative
		if err := validateArtifactBundlePath(bundlePath); err != nil {
			return err
		}
		file, err := copyFile(ctx, filename, filepath.Join(stagingRoot, filepath.FromSlash(bundlePath)), "", false)
		if err != nil {
			return err
		}
		file.Path = bundlePath
		files = append(files, file)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func collectActiveSnapshots(ctx context.Context, databasePath, snapshotRoot string, files map[string]manifestFile) ([]manifestActiveSnapshot, error) {
	db, err := openImmutableDB(databasePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, `SELECT
		a.tenant_id, a.index_version, a.fact_seq, a.checksum, a.artifact_uri,
		m.index_version, m.fact_seq, m.checksum, m.artifact_uri
		FROM active_snapshots a
		LEFT JOIN snapshot_manifests m
		  ON m.tenant_id=a.tenant_id AND m.index_version=a.index_version
		ORDER BY a.tenant_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	activeSnapshots := make([]manifestActiveSnapshot, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var tenantID, indexVersion, checksum, artifactURI string
		var factSeq int64
		var manifestIndex, manifestChecksum, manifestURI sql.NullString
		var manifestFact sql.NullInt64
		if err := rows.Scan(&tenantID, &indexVersion, &factSeq, &checksum, &artifactURI,
			&manifestIndex, &manifestFact, &manifestChecksum, &manifestURI); err != nil {
			return nil, err
		}
		if !manifestIndex.Valid || !manifestFact.Valid || !manifestChecksum.Valid || !manifestURI.Valid {
			return nil, fmt.Errorf("active snapshot %q has no snapshot manifest", tenantID)
		}
		if manifestIndex.String != indexVersion || manifestFact.Int64 != factSeq ||
			manifestChecksum.String != checksum || manifestURI.String != artifactURI {
			return nil, fmt.Errorf("active snapshot %q does not match its snapshot manifest", tenantID)
		}
		relative, err := artifactRelativePath(snapshotRoot, artifactURI)
		if err != nil {
			return nil, fmt.Errorf("active snapshot %q: %w", tenantID, err)
		}
		bundlePath := "snapshots/" + relative
		file, exists := files[pathKey(bundlePath)]
		if !exists {
			return nil, fmt.Errorf("active snapshot %q artifact %q was not copied", tenantID, bundlePath)
		}
		if file.SHA256 != checksum {
			return nil, fmt.Errorf("active snapshot %q artifact checksum does not match manifest", tenantID)
		}
		activeSnapshots = append(activeSnapshots, manifestActiveSnapshot{
			TenantID:       tenantID,
			IndexVersion:   indexVersion,
			FactSeq:        factSeq,
			Checksum:       checksum,
			ArtifactPath:   bundlePath,
			ArtifactSHA256: file.SHA256,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return activeSnapshots, nil
}

func publishStagingDirectory(staging, output string) error {
	info, err := os.Lstat(output)
	outputExisted := err == nil
	if err != nil && !isNotExist(err) {
		return err
	}
	if outputExisted {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("backup: output %s is not a real directory", output)
		}
		empty, err := directoryEmpty(output)
		if err != nil {
			return err
		}
		if !empty {
			return fmt.Errorf("backup: output directory %s is not empty", output)
		}
		if err := os.Remove(output); err != nil {
			return fmt.Errorf("backup: remove empty output directory: %w", err)
		}
	}
	if err := os.Rename(staging, output); err != nil {
		if outputExisted {
			_ = os.Mkdir(output, 0o700)
		}
		return fmt.Errorf("backup: publish bundle: %w", err)
	}
	return nil
}
