package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

const (
	databaseFileName = "qaq.db"
	manifestFileName = "manifest.json"
	maxManifestBytes = 16 << 20
)

type backupManifest struct {
	SchemaVersion   string                   `json:"schema_version"`
	CreatedAt       time.Time                `json:"created_at"`
	Mode            string                   `json:"mode"`
	Database        manifestDatabase         `json:"database"`
	Files           []manifestFile           `json:"files"`
	ActiveSnapshots []manifestActiveSnapshot `json:"active_snapshots"`
	TotalBytes      int64                    `json:"total_bytes"`
}

type manifestDatabase struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type manifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type manifestActiveSnapshot struct {
	TenantID       string `json:"tenant_id"`
	IndexVersion   string `json:"index_version"`
	FactSeq        int64  `json:"fact_seq"`
	Checksum       string `json:"checksum"`
	ArtifactPath   string `json:"artifact_path"`
	ArtifactSHA256 string `json:"artifact_sha256"`
}

func loadManifest(root string) (backupManifest, error) {
	manifestPath, err := secureBundlePath(root, manifestFileName)
	if err != nil {
		return backupManifest{}, fmt.Errorf("backup: manifest: %w", err)
	}
	info, err := lstatRegular(manifestPath)
	if err != nil {
		return backupManifest{}, fmt.Errorf("backup: manifest: %w", err)
	}
	if info.Size() > maxManifestBytes {
		return backupManifest{}, fmt.Errorf("backup: manifest exceeds %d bytes", maxManifestBytes)
	}
	data, err := readFileLimited(manifestPath, maxManifestBytes)
	if err != nil {
		return backupManifest{}, fmt.Errorf("backup: read manifest: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var manifest backupManifest
	if err := decoder.Decode(&manifest); err != nil {
		return backupManifest{}, fmt.Errorf("backup: decode manifest: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return backupManifest{}, fmt.Errorf("backup: decode manifest: %w", err)
	}
	if err := validateManifest(manifest); err != nil {
		return backupManifest{}, fmt.Errorf("backup: invalid manifest: %w", err)
	}
	return manifest, nil
}

func validateManifest(manifest backupManifest) error {
	if manifest.SchemaVersion != schemaVersion {
		return fmt.Errorf("schema_version = %q, want %q", manifest.SchemaVersion, schemaVersion)
	}
	if manifest.Mode != modeOnline && manifest.Mode != modeOffline {
		return fmt.Errorf("mode = %q, want online or offline", manifest.Mode)
	}
	if manifest.CreatedAt.IsZero() {
		return errors.New("created_at is required")
	}
	if manifest.Database.Path != databaseFileName {
		return fmt.Errorf("database.path = %q, want %q", manifest.Database.Path, databaseFileName)
	}
	if manifest.Database.Size < 0 {
		return errors.New("database.size must be non-negative")
	}
	if !validSHA256(manifest.Database.SHA256) {
		return errors.New("database.sha256 must be a lower-case SHA-256")
	}
	if manifest.Files == nil {
		return errors.New("files must be an array")
	}
	if manifest.ActiveSnapshots == nil {
		return errors.New("active_snapshots must be an array")
	}

	files := make(map[string]manifestFile, len(manifest.Files))
	var total int64
	for _, file := range manifest.Files {
		if err := validateArtifactBundlePath(file.Path); err != nil {
			return fmt.Errorf("files.path: %w", err)
		}
		if file.Size < 0 {
			return fmt.Errorf("files[%q].size must be non-negative", file.Path)
		}
		if !validSHA256(file.SHA256) {
			return fmt.Errorf("files[%q].sha256 must be a lower-case SHA-256", file.Path)
		}
		key := pathKey(file.Path)
		if _, exists := files[key]; exists {
			return fmt.Errorf("duplicate file path %q", file.Path)
		}
		files[key] = file
		if file.Size > math.MaxInt64-total {
			return errors.New("total_bytes overflows int64")
		}
		total += file.Size
	}
	if manifest.Database.Size > math.MaxInt64-total {
		return errors.New("total_bytes overflows int64")
	}
	total += manifest.Database.Size
	if manifest.TotalBytes < 0 || manifest.TotalBytes != total {
		return fmt.Errorf("total_bytes = %d, want %d", manifest.TotalBytes, total)
	}

	tenants := make(map[string]struct{}, len(manifest.ActiveSnapshots))
	for _, active := range manifest.ActiveSnapshots {
		if strings.TrimSpace(active.TenantID) == "" || strings.ContainsRune(active.TenantID, 0) {
			return errors.New("active_snapshots.tenant_id is required")
		}
		if strings.TrimSpace(active.IndexVersion) == "" || strings.ContainsRune(active.IndexVersion, 0) {
			return errors.New("active_snapshots.index_version is required")
		}
		if active.FactSeq < 0 {
			return errors.New("active_snapshots.fact_seq must be non-negative")
		}
		if !validSHA256(active.Checksum) {
			return errors.New("active_snapshots.checksum must be a lower-case SHA-256")
		}
		if !validSHA256(active.ArtifactSHA256) {
			return errors.New("active_snapshots.artifact_sha256 must be a lower-case SHA-256")
		}
		if err := validateSnapshotArtifactPath(active.ArtifactPath); err != nil {
			return fmt.Errorf("active_snapshots.artifact_path: %w", err)
		}
		file, exists := files[pathKey(active.ArtifactPath)]
		if !exists {
			return fmt.Errorf("active snapshot artifact %q is absent from files", active.ArtifactPath)
		}
		if file.SHA256 != active.ArtifactSHA256 || file.SHA256 != active.Checksum {
			return fmt.Errorf("active snapshot artifact %q checksum does not match files", active.ArtifactPath)
		}
		if _, exists := tenants[active.TenantID]; exists {
			return fmt.Errorf("duplicate active snapshot tenant %q", active.TenantID)
		}
		tenants[active.TenantID] = struct{}{}
	}
	return nil
}

func writeManifest(root string, manifest backupManifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("backup: encode manifest: %w", err)
	}
	data = append(data, '\n')
	if err := writeBytesAtomic(root, manifestFileName, data, false); err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	return nil
}
