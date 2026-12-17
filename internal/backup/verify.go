package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func verify(ctx context.Context, backupDir string) (Report, error) {
	started := time.Now()
	_, report, err := verifyBundle(ctx, backupDir)
	if err != nil {
		return Report{}, err
	}
	report.DurationMS = time.Since(started).Milliseconds()
	return report, nil
}

func verifyBundle(ctx context.Context, backupDir string) (manifest backupManifest, report Report, err error) {
	started := time.Now()
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w: %v", ErrVerificationFailed, err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return backupManifest{}, Report{}, err
	}
	root, err := requiredAbsolutePath("backup directory", backupDir)
	if err != nil {
		return backupManifest{}, Report{}, err
	}
	if err := validateExistingDirNoSymlink(root); err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: bundle root: %w", err)
	}
	manifest, err = loadManifest(root)
	if err != nil {
		return backupManifest{}, Report{}, err
	}

	databasePath, err := secureBundlePath(root, databaseFileName)
	if err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: database: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(databasePath + suffix); err == nil {
			return backupManifest{}, Report{}, fmt.Errorf("backup: unexpected database sidecar %s", databaseFileName+suffix)
		} else if !isNotExist(err) {
			return backupManifest{}, Report{}, fmt.Errorf("backup: inspect database sidecar: %w", err)
		}
	}
	databaseChecksum, databaseSize, err := hashFile(ctx, databasePath, manifest.Database.Size)
	if err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: database: %w", err)
	}
	if databaseSize != manifest.Database.Size || databaseChecksum != manifest.Database.SHA256 {
		return backupManifest{}, Report{}, fmt.Errorf("backup: database checksum or size mismatch")
	}

	actualPaths, err := listBundleArtifactFiles(ctx, root)
	if err != nil {
		return backupManifest{}, Report{}, err
	}
	actualSet := make(map[string]struct{}, len(actualPaths))
	for _, artifactPath := range actualPaths {
		actualSet[pathKey(artifactPath)] = struct{}{}
	}
	manifestSet := make(map[string]struct{}, len(manifest.Files))
	for _, file := range manifest.Files {
		key := pathKey(file.Path)
		if _, exists := manifestSet[key]; exists {
			return backupManifest{}, Report{}, fmt.Errorf("backup: duplicate manifest file %q", file.Path)
		}
		manifestSet[key] = struct{}{}
		if _, exists := actualSet[key]; !exists {
			return backupManifest{}, Report{}, fmt.Errorf("backup: manifest file %q is missing", file.Path)
		}
	}
	for artifactPath := range actualSet {
		if _, exists := manifestSet[artifactPath]; !exists {
			return backupManifest{}, Report{}, fmt.Errorf("backup: unlisted artifact %q", artifactPath)
		}
	}

	verifiedFiles := make(map[string]manifestFile, len(manifest.Files))
	for _, file := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return backupManifest{}, Report{}, err
		}
		filename, err := secureBundlePath(root, file.Path)
		if err != nil {
			return backupManifest{}, Report{}, fmt.Errorf("backup: file %q: %w", file.Path, err)
		}
		checksum, size, err := hashFile(ctx, filename, file.Size)
		if err != nil {
			return backupManifest{}, Report{}, fmt.Errorf("backup: file %q: %w", file.Path, err)
		}
		if size != file.Size || checksum != file.SHA256 {
			return backupManifest{}, Report{}, fmt.Errorf("backup: file %q checksum or size mismatch", file.Path)
		}
		verifiedFiles[pathKey(file.Path)] = file
	}

	db, err := openIntegrityDB(ctx, databasePath)
	if err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: database integrity: %w", err)
	}
	defer func() { _ = db.Close() }()
	var schemaVersion int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&schemaVersion); err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: read database schema version: %w", err)
	}
	if schemaVersion < 8 {
		return backupManifest{}, Report{}, fmt.Errorf("backup: database schema version = %d, want at least 8", schemaVersion)
	}
	if err := verifyActiveSnapshots(ctx, db, manifest, verifiedFiles); err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: active snapshots: %w", err)
	}
	if err := verifyArtifactReferences(ctx, db, filepath.Join(root, "snapshots"), filepath.Join(root, "uploads"), verifiedFiles); err != nil {
		return backupManifest{}, Report{}, fmt.Errorf("backup: artifact references: %w", err)
	}

	report = Report{
		SchemaVersion:   manifest.SchemaVersion,
		Mode:            manifest.Mode,
		OutputDir:       root,
		DatabaseSHA256:  manifest.Database.SHA256,
		FileCount:       len(manifest.Files),
		TotalBytes:      manifest.TotalBytes,
		ActiveSnapshots: len(manifest.ActiveSnapshots),
		DurationMS:      time.Since(started).Milliseconds(),
	}
	return manifest, report, nil
}

func listBundleArtifactFiles(ctx context.Context, root string) ([]string, error) {
	files := make([]string, 0)
	for _, prefix := range []string{"snapshots", "uploads"} {
		prefixRoot := filepath.Join(root, prefix)
		if err := validateExistingDirNoSymlink(prefixRoot); err != nil {
			return nil, fmt.Errorf("backup: %s: %w", prefix, err)
		}
		err := filepath.WalkDir(prefixRoot, func(filename string, entry fs.DirEntry, walkErr error) error {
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
			relative, err := filepath.Rel(root, filename)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			if err := validateArtifactBundlePath(relative); err != nil {
				return fmt.Errorf("%s: %w", filename, err)
			}
			files = append(files, relative)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("backup: list %s: %w", prefix, err)
		}
	}
	return files, nil
}

func openImmutableDB(databasePath string) (*sql.DB, error) {
	absolute, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, err
	}
	slash := filepath.ToSlash(absolute)
	uri := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(slash, "/")}
	params := []string{
		"mode=ro",
		"immutable=1",
		"_pragma=busy_timeout(5000)",
		"_pragma=query_only(ON)",
	}
	db, err := sql.Open("sqlite", uri.String()+"?"+strings.Join(params, "&"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

func openIntegrityDB(ctx context.Context, databasePath string) (*sql.DB, error) {
	db, err := openImmutableDB(databasePath)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	checked := 0
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			_ = db.Close()
			return nil, err
		}
		if result != "ok" {
			_ = db.Close()
			return nil, fmt.Errorf("integrity_check = %q", result)
		}
		checked++
	}
	if err := rows.Err(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if checked == 0 {
		_ = db.Close()
		return nil, errors.New("integrity_check returned no result")
	}
	return db, nil
}

type activeSnapshotRow struct {
	tenantID     string
	indexVersion string
	factSeq      int64
	checksum     string
	artifactURI  string
}

func verifyActiveSnapshots(ctx context.Context, db *sql.DB, manifest backupManifest, files map[string]manifestFile) error {
	rows, err := db.QueryContext(ctx, `SELECT
		a.tenant_id, a.index_version, a.fact_seq, a.checksum, a.artifact_uri,
		m.index_version, m.fact_seq, m.checksum, m.artifact_uri
		FROM active_snapshots a
		LEFT JOIN snapshot_manifests m
		  ON m.tenant_id=a.tenant_id AND m.index_version=a.index_version
		ORDER BY a.tenant_id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	rowsByTenant := make(map[string]activeSnapshotRow)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var row activeSnapshotRow
		var manifestIndex, manifestChecksum, manifestURI sql.NullString
		var manifestFact sql.NullInt64
		if err := rows.Scan(&row.tenantID, &row.indexVersion, &row.factSeq, &row.checksum, &row.artifactURI,
			&manifestIndex, &manifestFact, &manifestChecksum, &manifestURI); err != nil {
			return err
		}
		if !manifestIndex.Valid || !manifestFact.Valid || !manifestChecksum.Valid || !manifestURI.Valid {
			return fmt.Errorf("active snapshot %q has no snapshot manifest", row.tenantID)
		}
		if manifestIndex.String != row.indexVersion || manifestFact.Int64 != row.factSeq ||
			manifestChecksum.String != row.checksum || manifestURI.String != row.artifactURI {
			return fmt.Errorf("active snapshot %q does not match its snapshot manifest", row.tenantID)
		}
		rowsByTenant[row.tenantID] = row
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(rowsByTenant) != len(manifest.ActiveSnapshots) {
		return fmt.Errorf("database has %d active snapshots, manifest has %d", len(rowsByTenant), len(manifest.ActiveSnapshots))
	}
	for _, active := range manifest.ActiveSnapshots {
		row, exists := rowsByTenant[active.TenantID]
		if !exists {
			return fmt.Errorf("manifest active snapshot %q is absent from database", active.TenantID)
		}
		if row.indexVersion != active.IndexVersion || row.factSeq != active.FactSeq || row.checksum != active.Checksum {
			return fmt.Errorf("active snapshot %q does not match manifest", active.TenantID)
		}
		file, exists := files[pathKey(active.ArtifactPath)]
		if !exists || file.SHA256 != active.ArtifactSHA256 || file.SHA256 != active.Checksum {
			return fmt.Errorf("active snapshot %q artifact checksum mismatch", active.TenantID)
		}
		if err := artifactURIMatchesPath(row.artifactURI, active.ArtifactPath); err != nil {
			return fmt.Errorf("active snapshot %q: %w", active.TenantID, err)
		}
	}
	return nil
}

func verifyArtifactReferences(ctx context.Context, db *sql.DB, snapshotRoot, uploadRoot string, files map[string]manifestFile) error {
	rows, err := db.QueryContext(ctx, `SELECT tenant_id, index_version, checksum, artifact_uri FROM snapshot_manifests ORDER BY tenant_id, index_version`)
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		var tenantID, indexVersion, checksum, artifactURI string
		if err := rows.Scan(&tenantID, &indexVersion, &checksum, &artifactURI); err != nil {
			_ = rows.Close()
			return err
		}
		bundlePath, err := artifactBundlePath("snapshots", snapshotRoot, artifactURI)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("snapshot %s/%s: %w", tenantID, indexVersion, err)
		}
		file, exists := files[pathKey(bundlePath)]
		if !exists {
			_ = rows.Close()
			return fmt.Errorf("snapshot %s/%s artifact %q was not copied", tenantID, indexVersion, bundlePath)
		}
		if file.SHA256 != checksum {
			_ = rows.Close()
			return fmt.Errorf("snapshot %s/%s artifact checksum mismatch", tenantID, indexVersion)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	uploadRows, err := db.QueryContext(ctx, `SELECT upload_id, file_id, sha256, artifact_uri FROM upload_files WHERE artifact_uri != '' ORDER BY upload_id, file_id`)
	if err != nil {
		return err
	}
	defer func() { _ = uploadRows.Close() }()
	for uploadRows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var uploadID, fileID, checksum, artifactURI string
		if err := uploadRows.Scan(&uploadID, &fileID, &checksum, &artifactURI); err != nil {
			return err
		}
		bundlePath, err := artifactBundlePath("uploads", uploadRoot, artifactURI)
		if err != nil {
			return fmt.Errorf("upload %s/%s: %w", uploadID, fileID, err)
		}
		file, exists := files[pathKey(bundlePath)]
		if !exists {
			return fmt.Errorf("upload %s/%s artifact %q was not copied", uploadID, fileID, bundlePath)
		}
		if file.SHA256 != checksum {
			return fmt.Errorf("upload %s/%s artifact checksum mismatch", uploadID, fileID)
		}
	}
	return uploadRows.Err()
}

func artifactBundlePath(prefix, root, artifactURI string) (string, error) {
	relative, err := artifactRelativePath(root, artifactURI)
	if err == nil {
		return prefix + "/" + relative, nil
	}
	candidate, absolute, parseErr := artifactURIPath(artifactURI)
	if parseErr != nil || !absolute {
		return "", err
	}
	normalized := strings.ReplaceAll(candidate, "\\", "/")
	marker := "/" + prefix + "/"
	if index := strings.LastIndex(normalized, marker); index >= 0 {
		relative = normalized[index+len(marker):]
		if validateErr := validateBundlePath(relative); validateErr == nil {
			return prefix + "/" + relative, nil
		}
	}
	return "", err
}

func artifactRelativePath(root, artifactURI string) (string, error) {
	candidate, absolute, err := artifactURIPath(artifactURI)
	if err != nil {
		return "", err
	}
	if !absolute {
		candidate = filepath.Join(root, candidate)
	}
	candidate = filepath.Clean(candidate)
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if !pathWithinRoot(rootAbs, candidate) {
		return "", errors.New("artifact_uri escapes snapshot root")
	}
	relative, err := filepath.Rel(rootAbs, candidate)
	if err != nil {
		return "", err
	}
	relative = filepath.ToSlash(relative)
	if err := validateBundlePath(relative); err != nil {
		return "", fmt.Errorf("artifact_uri: %w", err)
	}
	return relative, nil
}

func artifactURIMatchesPath(artifactURI, artifactPath string) error {
	candidate, absolute, err := artifactURIPath(artifactURI)
	if err != nil {
		return err
	}
	expected := strings.TrimPrefix(artifactPath, "snapshots/")
	normalized := filepath.ToSlash(filepath.Clean(candidate))
	if !absolute {
		if normalized == expected {
			return nil
		}
		return fmt.Errorf("artifact_uri %q does not match %q", artifactURI, artifactPath)
	}
	match := strings.HasSuffix(normalized, "/"+expected)
	if runtime.GOOS == "windows" {
		match = strings.HasSuffix(strings.ToLower(normalized), "/"+strings.ToLower(expected))
	}
	if !match {
		return fmt.Errorf("artifact_uri %q does not match %q", artifactURI, artifactPath)
	}
	return nil
}

func artifactURIPath(artifactURI string) (string, bool, error) {
	if strings.TrimSpace(artifactURI) == "" {
		return "", false, errors.New("artifact_uri is empty")
	}
	candidate := artifactURI
	if strings.Contains(artifactURI, "://") || strings.HasPrefix(strings.ToLower(artifactURI), "file:") {
		parsed, err := url.Parse(artifactURI)
		if err != nil {
			return "", false, fmt.Errorf("parse artifact_uri: %w", err)
		}
		if !strings.EqualFold(parsed.Scheme, "file") || parsed.Opaque != "" || parsed.User != nil ||
			parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", false, errors.New("artifact_uri must be a local file path or file URI")
		}
		if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			return "", false, errors.New("artifact_uri host is not allowed")
		}
		candidate = parsed.Path
		if runtime.GOOS == "windows" && len(candidate) >= 3 && candidate[0] == '/' && candidate[2] == ':' {
			candidate = candidate[1:]
		}
	}
	if candidate == "" || strings.ContainsRune(candidate, 0) {
		return "", false, errors.New("artifact_uri path is empty or invalid")
	}
	candidate = filepath.FromSlash(candidate)
	return candidate, filepath.IsAbs(candidate), nil
}
