// Package upload defines the shared two-stage upload manifest rules used by
// qaqd and qaq-worker. It deliberately has no storage or transport dependencies.
package upload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

const (
	// MaxFiles is the frozen per-session file count limit for M3-1.
	MaxFiles = 100
	// MaxFileBytes is the hard per-file transport limit for the unary gRPC
	// UploadFile RPC. Policy may lower this limit but cannot raise it silently.
	MaxFileBytes int64 = 32 << 20
)

var (
	fileIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	pathPattern   = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	sha256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// FileManifest is the client-declared identity and integrity metadata for one
// uploaded file. The server assigns no trust to path beyond validation.
type FileManifest struct {
	FileID    string `json:"file_id"`
	Path      string `json:"path"`
	Format    string `json:"format"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// ValidateManifest validates the frozen M3-1 upload envelope.
func ValidateManifest(files []FileManifest, maxFileBytes, maxTotalBytes int64) error {
	if len(files) == 0 {
		return fmt.Errorf("upload manifest must contain at least one file")
	}
	if len(files) > MaxFiles {
		return fmt.Errorf("upload manifest contains %d files; maximum is %d", len(files), MaxFiles)
	}
	if maxFileBytes <= 0 || maxTotalBytes <= 0 {
		return fmt.Errorf("upload policy limits must be positive")
	}
	if maxFileBytes > MaxFileBytes {
		return fmt.Errorf("upload max_file_bytes %d exceeds transport limit %d", maxFileBytes, MaxFileBytes)
	}

	seenIDs := make(map[string]struct{}, len(files))
	seenPaths := make(map[string]struct{}, len(files))
	var total int64
	for index, file := range files {
		if !fileIDPattern.MatchString(file.FileID) {
			return fmt.Errorf("upload file %d has invalid file_id", index)
		}
		if _, exists := seenIDs[file.FileID]; exists {
			return fmt.Errorf("duplicate upload file_id %q", file.FileID)
		}
		seenIDs[file.FileID] = struct{}{}
		if !SafeRelativePath(file.Path) {
			return fmt.Errorf("upload file %q has invalid path", file.FileID)
		}
		if _, exists := seenPaths[file.Path]; exists {
			return fmt.Errorf("duplicate upload path %q", file.Path)
		}
		seenPaths[file.Path] = struct{}{}
		if file.Format != "md" && file.Format != "text" {
			return fmt.Errorf("upload file %q has unsupported format %q", file.FileID, file.Format)
		}
		if file.SizeBytes < 0 {
			return fmt.Errorf("upload file %q has negative size_bytes", file.FileID)
		}
		if file.SizeBytes > maxFileBytes {
			return fmt.Errorf("upload file %q exceeds max_file_bytes %d", file.FileID, maxFileBytes)
		}
		if file.SizeBytes > maxTotalBytes-total {
			return fmt.Errorf("upload manifest exceeds max_total_bytes %d", maxTotalBytes)
		}
		total += file.SizeBytes
		if !sha256Pattern.MatchString(file.SHA256) {
			return fmt.Errorf("upload file %q has invalid sha256", file.FileID)
		}
	}
	return nil
}

// SafePathComponent reports whether value can be used as one portable path
// component on both Windows and POSIX. It is intentionally stricter than the
// wire identifier pattern because identifiers become filesystem directories.
func SafePathComponent(value string) bool {
	return value != "" && len(value) <= 128 && value != "." && value != ".." &&
		!strings.ContainsAny(value, "/\\:\x00")
}

// SafeRelativePath reports whether path is a portable relative package path.
func SafeRelativePath(value string) bool {
	if value == "" || len(value) > 1024 || !pathPattern.MatchString(value) {
		return false
	}
	if strings.HasPrefix(value, "/") || strings.Contains(value, "\\") {
		return false
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return path.Clean(value) == value
}

// ManifestSHA256 computes the frozen commit manifest hash: compact UTF-8 JSON
// array of file manifests sorted by file_id, with struct field order preserved.
func ManifestSHA256(files []FileManifest) string {
	ordered := append([]FileManifest(nil), files...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].FileID < ordered[j].FileID })
	encoded, _ := json.Marshal(ordered)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}
