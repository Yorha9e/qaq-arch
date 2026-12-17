package upload

import (
	"strings"
	"testing"
)

func TestValidateManifestAndStableHash(t *testing.T) {
	files := []FileManifest{
		{FileID: "file-b", Path: "docs/b.md", Format: "md", SizeBytes: 2, SHA256: strings.Repeat("b", 64)},
		{FileID: "file-a", Path: "docs/a.txt", Format: "text", SizeBytes: 1, SHA256: strings.Repeat("a", 64)},
	}
	if err := ValidateManifest(files, 10, 10); err != nil {
		t.Fatalf("ValidateManifest: %v", err)
	}
	reordered := []FileManifest{files[1], files[0]}
	if first, second := ManifestSHA256(files), ManifestSHA256(reordered); first != second {
		t.Fatalf("manifest hash depends on input order: %s != %s", first, second)
	}
}

func TestValidateManifestRejectsUnsafeAndOversizedFiles(t *testing.T) {
	base := FileManifest{FileID: "file-1", Path: "docs/a.md", Format: "md", SizeBytes: 1, SHA256: strings.Repeat("a", 64)}
	tests := []struct {
		name   string
		mutate func(*FileManifest)
	}{
		{name: "parent traversal", mutate: func(file *FileManifest) { file.Path = "../secret.md" }},
		{name: "absolute path", mutate: func(file *FileManifest) { file.Path = "/secret.md" }},
		{name: "backslash path", mutate: func(file *FileManifest) { file.Path = `docs\a.md` }},
		{name: "structured format", mutate: func(file *FileManifest) { file.Format = "structured" }},
		{name: "bad hash", mutate: func(file *FileManifest) { file.SHA256 = "bad" }},
		{name: "too large", mutate: func(file *FileManifest) { file.SizeBytes = 11 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			file := base
			test.mutate(&file)
			if err := ValidateManifest([]FileManifest{file}, 10, 10); err == nil {
				t.Fatal("ValidateManifest accepted invalid file")
			}
		})
	}
}

func TestSafePathComponentRejectsTraversalAndWindowsSeparators(t *testing.T) {
	for _, value := range []string{"", ".", "..", "../escape", "a/b", `a\b`, "a:b", "a\x00b"} {
		if SafePathComponent(value) {
			t.Fatalf("SafePathComponent(%q) = true", value)
		}
	}
	if !SafePathComponent("tenant-1") {
		t.Fatal("safe tenant component was rejected")
	}
}

func TestValidateManifestRejectsDuplicateIdentityAndTotalOverflow(t *testing.T) {
	file := FileManifest{FileID: "file-1", Path: "docs/a.md", Format: "md", SizeBytes: 6, SHA256: strings.Repeat("a", 64)}
	if err := ValidateManifest([]FileManifest{file, file}, 10, 10); err == nil {
		t.Fatal("duplicate file_id was accepted")
	}
	other := file
	other.FileID = "file-2"
	other.Path = "docs/b.md"
	if err := ValidateManifest([]FileManifest{file, other}, 10, 10); err == nil {
		t.Fatal("max_total_bytes overflow was accepted")
	}
}
