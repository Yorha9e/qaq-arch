package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func isNotExist(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, os.ErrNotExist)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func readFileLimited(filename string, limit int64) ([]byte, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return data, nil
}

func lstatRegular(filename string) (os.FileInfo, error) {
	info, err := os.Lstat(filename)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symlink", filename)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filename)
	}
	return info, nil
}

func validateNoSymlinkComponents(filename string) error {
	abs, err := filepath.Abs(filename)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(abs)
	rest := strings.TrimPrefix(abs, volume)
	current := volume + string(os.PathSeparator)
	if volume == "" {
		current = string(os.PathSeparator)
	}
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' })
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) || isNotExist(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", current)
		}
		if index < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("%s is not a directory", current)
		}
	}
	return nil
}

func validateExistingDirNoSymlink(root string) error {
	if err := validateNoSymlinkComponents(root); err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", root)
	}
	return nil
}

func validateOptionalDirNoSymlink(root string) error {
	if err := validateNoSymlinkComponents(root); err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if isNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", root)
	}
	return nil
}

func ensureDirectory(root string) error {
	if err := validateNoSymlinkComponents(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	return validateExistingDirNoSymlink(root)
}

func validateBundlePath(relative string) error {
	if strings.TrimSpace(relative) == "" {
		return errors.New("path is empty")
	}
	if strings.ContainsRune(relative, 0) {
		return errors.New("path contains NUL")
	}
	if strings.Contains(relative, "\\") {
		return errors.New("path must use forward slashes")
	}
	if strings.HasPrefix(relative, "/") || filepath.IsAbs(relative) || filepath.VolumeName(relative) != "" {
		return errors.New("absolute paths are not allowed")
	}
	if len(relative) >= 2 && relative[1] == ':' {
		return errors.New("volume-qualified paths are not allowed")
	}
	if path.Clean(relative) != relative || relative == "." {
		return errors.New("path is not clean")
	}
	for _, component := range strings.Split(relative, "/") {
		if component == "" || component == "." || component == ".." {
			return errors.New("path contains an empty or traversal component")
		}
	}
	return nil
}

func validateArtifactBundlePath(relative string) error {
	if err := validateBundlePath(relative); err != nil {
		return err
	}
	if !strings.HasPrefix(relative, "snapshots/") && !strings.HasPrefix(relative, "uploads/") {
		return errors.New("artifact path must be under snapshots/ or uploads/")
	}
	if strings.TrimPrefix(strings.TrimPrefix(relative, "snapshots/"), "uploads/") == "" {
		return errors.New("artifact path must name a file")
	}
	return nil
}

func validateSnapshotArtifactPath(relative string) error {
	if err := validateBundlePath(relative); err != nil {
		return err
	}
	if !strings.HasPrefix(relative, "snapshots/") || strings.TrimPrefix(relative, "snapshots/") == "" {
		return errors.New("snapshot artifact path must be under snapshots/")
	}
	return nil
}

func secureBundlePath(root, relative string) (string, error) {
	if err := validateBundlePath(relative); err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(rootAbs, filepath.FromSlash(relative))
	if !pathWithinRoot(rootAbs, candidate) {
		return "", errors.New("path escapes bundle root")
	}
	if err := validateNoSymlinkComponents(candidate); err != nil {
		return "", err
	}
	if _, err := lstatRegular(candidate); err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", err
	}
	resolvedCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if !pathWithinRoot(resolvedRoot, resolvedCandidate) {
		return "", errors.New("path resolves outside bundle root")
	}
	return resolvedCandidate, nil
}

func pathWithinRoot(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative)
}

func pathsOverlap(first, second string) bool {
	return pathWithinRoot(first, second) || pathWithinRoot(second, first)
}

func pathKey(value string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(value)
	}
	return value
}

func validSHA256(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func hashFile(ctx context.Context, filename string, expectedSize int64) (string, int64, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	info, err := lstatRegular(filename)
	if err != nil {
		return "", 0, err
	}
	if expectedSize >= 0 && info.Size() != expectedSize {
		return "", 0, fmt.Errorf("%s size = %d, want %d", filename, info.Size(), expectedSize)
	}
	file, err := os.Open(filename)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	size, err := io.CopyBuffer(hasher, contextReader{ctx: ctx, r: file}, make([]byte, 128*1024))
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, nil
}

func stageFile(ctx context.Context, source, destinationDir, expectedSHA256 string) (manifestFile, string, error) {
	if err := ctx.Err(); err != nil {
		return manifestFile{}, "", err
	}
	info, err := lstatRegular(source)
	if err != nil {
		return manifestFile{}, "", err
	}
	input, err := os.Open(source)
	if err != nil {
		return manifestFile{}, "", err
	}
	defer func() { _ = input.Close() }()
	openedInfo, err := input.Stat()
	if err != nil {
		return manifestFile{}, "", err
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return manifestFile{}, "", fmt.Errorf("%s changed while opening", source)
	}

	temp, err := os.CreateTemp(destinationDir, ".backup-file-*")
	if err != nil {
		return manifestFile{}, "", err
	}
	tempPath := temp.Name()
	keep := false
	defer func() {
		_ = temp.Close()
		if !keep {
			_ = os.Remove(tempPath)
		}
	}()
	if err := temp.Chmod(0o600); err != nil {
		return manifestFile{}, "", err
	}
	hasher := sha256.New()
	size, err := io.CopyBuffer(io.MultiWriter(temp, hasher), contextReader{ctx: ctx, r: input}, make([]byte, 128*1024))
	if err != nil {
		return manifestFile{}, "", err
	}
	if err := temp.Sync(); err != nil {
		return manifestFile{}, "", err
	}
	if err := temp.Close(); err != nil {
		return manifestFile{}, "", err
	}
	checksum := hex.EncodeToString(hasher.Sum(nil))
	if expectedSHA256 != "" && checksum != expectedSHA256 {
		return manifestFile{}, "", fmt.Errorf("%s checksum = %s, want %s", source, checksum, expectedSHA256)
	}
	keep = true
	return manifestFile{Size: size, SHA256: checksum}, tempPath, nil
}

func copyFile(ctx context.Context, source, destination, expectedSHA256 string, overwrite bool) (manifestFile, error) {
	if err := ensureDirectory(filepath.Dir(destination)); err != nil {
		return manifestFile{}, err
	}
	staged, tempPath, err := stageFile(ctx, source, filepath.Dir(destination), expectedSHA256)
	if err != nil {
		return manifestFile{}, err
	}
	if err := publishFile(tempPath, destination, overwrite); err != nil {
		_ = os.Remove(tempPath)
		return manifestFile{}, err
	}
	return staged, nil
}

func writeBytesAtomic(root, name string, data []byte, overwrite bool) error {
	if err := validateBundlePath(name); err != nil {
		return err
	}
	temp, err := os.CreateTemp(root, ".backup-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	keep := false
	defer func() {
		_ = temp.Close()
		if !keep {
			_ = os.Remove(tempPath)
		}
	}()
	if err := temp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := temp.Write(data); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := publishFile(tempPath, filepath.Join(root, filepath.FromSlash(name)), overwrite); err != nil {
		return err
	}
	keep = true
	return nil
}

func publishFile(tempPath, destination string, overwrite bool) error {
	if !overwrite {
		if _, err := os.Lstat(destination); err == nil {
			return fmt.Errorf("%s already exists", destination)
		} else if !isNotExist(err) {
			return err
		}
	}
	if err := os.Rename(tempPath, destination); err == nil {
		return nil
	} else {
		if !overwrite || runtime.GOOS != "windows" {
			return fmt.Errorf("backup: publish %s: %w", destination, err)
		}
		// Windows may refuse to rename over an existing destination. The
		// destination is preflighted as a regular file, so remove and retry.
		info, statErr := os.Lstat(destination)
		if statErr != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("backup: publish %s: %w", destination, err)
		}
		if removeErr := os.Remove(destination); removeErr != nil {
			return fmt.Errorf("backup: replace %s: %w", destination, removeErr)
		}
		if renameErr := os.Rename(tempPath, destination); renameErr != nil {
			return fmt.Errorf("backup: publish %s after replace: %w", destination, renameErr)
		}
		return nil
	}
}

func directoryEmpty(root string) (bool, error) {
	info, err := os.Lstat(root)
	if isNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("%s is not a real directory", root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	return len(entries) == 0, nil
}

func isWorkerTempFile(name string) bool {
	return strings.HasPrefix(name, ".index-") && strings.HasSuffix(name, ".tmp")
}
