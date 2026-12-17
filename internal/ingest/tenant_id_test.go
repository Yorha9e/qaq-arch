package ingest

import (
	"testing"
)

func TestNormalizeMarkdownUsesTenantAwareIDs(t *testing.T) {
	normalize := func(tenantID string) []Entry {
		entries, err := NormalizeMarkdown("doc.md", "# S\n\nbody", "project:p1", "p1", tenantID, "project_doc")
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("entries = %d, want 1", len(entries))
		}
		return entries
	}
	internalEntries := normalize("internal")
	tenantA := normalize("tenant-a")
	tenantB := normalize("tenant-b")
	if tenantA[0].ID == tenantB[0].ID {
		t.Fatal("different tenants produced the same entry ID")
	}
	wantInternal := EntryID(ContentHash("project:p1", "p1", "doc.md", "S", 0, "body"))
	if internalEntries[0].ID != wantInternal {
		t.Fatalf("internal entry ID = %s, want v1 %s", internalEntries[0].ID, wantInternal)
	}
	if tenantA[0].ID == wantInternal {
		t.Fatal("non-internal tenant unexpectedly used v1 ID")
	}
}
