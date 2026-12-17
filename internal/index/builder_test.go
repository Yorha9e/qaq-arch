package index

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

type builderTestEntry struct {
	id           string
	path         string
	section      string
	text         string
	quotePrefix  string
	quoteSuffix  string
	status       string
	projectID    string
	blockIdx     int64
	version      int64
	supersedesID string
	createdSeq   int64
}

func TestBuildArtifactUsesOneReadConnectionAndFactFence(t *testing.T) {
	db := newBuilderTestDB(t)
	db.RO().SetMaxOpenConns(1)
	insertBuilderEvent(t, db, 1, 1767223200000) // 2026-01-01T20:00:00Z
	insertBuilderEvent(t, db, 2, 1767309600000)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_one", path: "a.md", section: "A", text: "one", status: "active", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_partner", path: "b.md", section: "B", text: "partner", status: "active", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_future", path: "c.md", section: "C", text: "future", status: "active", createdSeq: 2})
	insertBuilderRelation(t, db, "e_one", "conflict", "e_partner", 1)
	insertBuilderRelation(t, db, "e_one", "alias", "e_future", 3)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	manifest, data, err := BuildArtifact(ctx, db, "t1", "idx-1", "snapshot.json", "model-1", 2, 2)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	if manifest.FactSeq != 2 {
		t.Fatalf("manifest fact seq = %d, want 2", manifest.FactSeq)
	}
	artifact := decodeBuilderArtifact(t, data)
	if len(artifact.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(artifact.Items))
	}
	byID := builderItemsByID(artifact.Items)
	one := byID["e_one"]
	if one.CanonicalID != "" || one.Alias {
		t.Fatalf("future relation leaked into artifact: %+v", one)
	}
	if !one.Conflict || !reflect.DeepEqual(one.ConflictWith, []string{"e_partner"}) {
		t.Fatalf("fenced conflict = %+v", one)
	}
	if _, ok := byID["e_future"]; !ok {
		t.Fatal("entry at fact_seq was excluded")
	}
}

func TestBuildArtifactRejectsHistoricalFactSequence(t *testing.T) {
	db := newBuilderTestDB(t)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_one", path: "a.md", text: "one", status: "active", createdSeq: 1})
	if _, _, err := BuildArtifact(context.Background(), db, "t1", "idx-old", "snapshot.json", "model-1", 2, 0); err == nil {
		t.Fatal("historical fact_seq rebuild should fail closed without entry version history")
	}
}

func TestBuildArtifactCanonicalPrioritizesAliasAndStableFirstRow(t *testing.T) {
	db := newBuilderTestDB(t)
	for _, id := range []string{"e_alias", "e_dup", "e_first", "e_second", "e_only_dup"} {
		insertBuilderEntry(t, db, builderTestEntry{id: id, path: id + ".md", text: id, status: "active", createdSeq: 1})
	}
	insertBuilderRelation(t, db, "e_alias", "duplicate", "e_dup", 1)
	insertBuilderRelation(t, db, "e_alias", "alias", "e_second", 1)
	insertBuilderRelation(t, db, "e_alias", "alias", "e_first", 1)
	insertBuilderRelation(t, db, "e_only_dup", "duplicate", "e_dup", 1)

	_, data, err := BuildArtifact(context.Background(), db, "t1", "idx-1", "snapshot.json", "model-1", 2, 1)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	items := builderItemsByID(decodeBuilderArtifact(t, data).Items)
	if got := items["e_alias"]; !got.Alias || got.CanonicalID != "e_first" {
		t.Fatalf("alias canonical = %+v, want lexical first e_first", got)
	}
	if got := items["e_only_dup"]; !got.Alias || got.CanonicalID != "e_dup" {
		t.Fatalf("duplicate canonical = %+v, want e_dup", got)
	}
}

func TestBuildArtifactPreservesSupersedesID(t *testing.T) {
	db := newBuilderTestDB(t)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_old", path: "a.md", text: "old", status: "historical", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_new", path: "a.md", text: "new", status: "active", supersedesID: "e_old", createdSeq: 2})

	_, data, err := BuildArtifact(context.Background(), db, "t1", "idx-1", "snapshot.json", "model-1", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	items := builderItemsByID(decodeBuilderArtifact(t, data).Items)
	if got := items["e_new"].SupersedesID; got != "e_old" {
		t.Fatalf("supersedes_id = %q, want e_old", got)
	}
}

func TestBuildArtifactAnchorStatesUseActivePendingFingerprints(t *testing.T) {
	db := newBuilderTestDB(t)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_active", path: "a.md", section: "S", text: "same text", quotePrefix: "same", quoteSuffix: "text", status: "active", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_drift_same", path: "a.md", section: "S", text: "changed text", quotePrefix: "changed", quoteSuffix: "text", status: "draft", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_drift_moved", path: "a.md", section: "Other", text: "same text", quotePrefix: "same", quoteSuffix: "text", status: "draft", blockIdx: 1, createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_unknown", path: "b.md", section: "S", text: "same text", quotePrefix: "same", quoteSuffix: "text", status: "draft", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_pending", path: "c.md", section: "S", text: "pending text", quotePrefix: "pending", quoteSuffix: "text", status: "pending", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_copy", path: "c.md", section: "S", text: "pending text", quotePrefix: "pending", quoteSuffix: "text", status: "draft", createdSeq: 1})

	_, data, err := BuildArtifact(context.Background(), db, "t1", "idx-1", "snapshot.json", "model-1", 2, 1)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	items := builderItemsByID(decodeBuilderArtifact(t, data).Items)
	for id, want := range map[string]string{
		"e_active":      "resolved",
		"e_drift_same":  "drifted",
		"e_drift_moved": "drifted",
		"e_unknown":     "unknown",
		"e_pending":     "resolved",
		"e_copy":        "resolved",
	} {
		if got := items[id].AnchorState; got != want {
			t.Errorf("%s anchor state = %q, want %q", id, got, want)
		}
	}
}

func TestBuildArtifactDateUsesLocalTimezoneAndRejectsInvalidTimestamps(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("UTC+8", 8*60*60)
	defer func() { time.Local = oldLocal }()

	db := newBuilderTestDB(t)
	insertBuilderEvent(t, db, 1, time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC).UnixMilli())
	insertBuilderEvent(t, db, 2, 0)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_date", path: "date.md", text: "date", status: "active", createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_zero", path: "zero.md", text: "zero", status: "active", createdSeq: 2})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_missing", path: "missing.md", text: "missing", status: "active", createdSeq: 3})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_seq_zero", path: "seq-zero.md", text: "seq zero", status: "active", createdSeq: 0})

	_, data, err := BuildArtifact(context.Background(), db, "t1", "idx-1", "snapshot.json", "model-1", 2, 3)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	items := builderItemsByID(decodeBuilderArtifact(t, data).Items)
	if got := items["e_date"].Date; got != "2026-01-02" {
		t.Fatalf("local date = %q, want 2026-01-02", got)
	}
	for _, id := range []string{"e_zero", "e_missing", "e_seq_zero"} {
		if got := items[id].Date; got != "" {
			t.Errorf("%s date = %q, want empty", id, got)
		}
	}
}

func TestBuildArtifactDocumentTextJoinsBlocksByPathAndVersion(t *testing.T) {
	db := newBuilderTestDB(t)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_v1_b1", path: "docs/guide.md", section: "Build", text: "second", status: "active", blockIdx: 1, version: 1, createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_v1_b0", path: "docs/guide.md", section: "Build", text: "first", status: "active", blockIdx: 0, version: 1, createdSeq: 1})
	insertBuilderEntry(t, db, builderTestEntry{id: "e_v2_b0", path: "docs/guide.md", section: "Build", text: "third", status: "active", blockIdx: 0, version: 2, createdSeq: 1})

	manifest, data, err := BuildArtifact(context.Background(), db, "t1", "idx-1", "snapshot.json", "model-1", 2, 1)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	artifact := decodeBuilderArtifact(t, data)
	if len(artifact.Documents) != 2 {
		t.Fatalf("documents = %d, want 2 versions", len(artifact.Documents))
	}
	docs := make(map[int64]Document, len(artifact.Documents))
	for _, doc := range artifact.Documents {
		docs[doc.Version] = doc
	}
	if docs[1].Text != "first\n\nsecond" || docs[2].Text != "third\n\nsecond" {
		t.Fatalf("versioned documents = %+v", docs)
	}
	item := builderItemsByID(artifact.Items)["e_v1_b0"]
	if item.Path != "docs/guide.md" || item.Section != "Build" || item.Title != "guide Build" {
		t.Fatalf("item path/title metadata = %+v", item)
	}

	backend := NewMemoryBackend()
	if err := backend.Activate(context.Background(), manifest, data); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	version := int64(1)
	response, err := backend.FetchDocument(context.Background(), &indexv1.FetchDocumentRequest{
		Context:  &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1"},
		Document: &indexv1.FetchDocumentRequest_Path{Path: "docs/guide.md"},
		Version:  &version,
	})
	if err != nil {
		t.Fatalf("FetchDocument: %v", err)
	}
	if response.Text != "first\n\nsecond" {
		t.Fatalf("FetchDocument text = %q", response.Text)
	}
}

func TestBuildArtifactConflictWithIsSortedAndDeduplicated(t *testing.T) {
	db := newBuilderTestDB(t)
	for _, id := range []string{"e_a", "e_b", "e_c"} {
		insertBuilderEntry(t, db, builderTestEntry{id: id, path: id + ".md", text: id, status: "active", createdSeq: 1})
	}
	insertBuilderRelation(t, db, "e_a", "conflict", "e_c", 1)
	insertBuilderRelation(t, db, "e_a", "conflict", "e_b", 1)
	insertBuilderRelation(t, db, "e_b", "conflict", "e_a", 1)

	_, data, err := BuildArtifact(context.Background(), db, "t1", "idx-1", "snapshot.json", "model-1", 2, 1)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	items := builderItemsByID(decodeBuilderArtifact(t, data).Items)
	if got := items["e_a"].ConflictWith; !reflect.DeepEqual(got, []string{"e_b", "e_c"}) {
		t.Fatalf("e_a conflict_with = %v", got)
	}
	if got := items["e_b"].ConflictWith; !reflect.DeepEqual(got, []string{"e_a"}) {
		t.Fatalf("e_b conflict_with = %v", got)
	}
	if got := items["e_c"].ConflictWith; !reflect.DeepEqual(got, []string{"e_a"}) {
		t.Fatalf("e_c conflict_with = %v", got)
	}
}

func TestBuildArtifactIgnoresSelfAlias(t *testing.T) {
	db := newBuilderTestDB(t)
	insertBuilderEntry(t, db, builderTestEntry{id: "e_self", path: "self.md", text: "self", status: "active", createdSeq: 1})
	insertBuilderRelation(t, db, "e_self", "alias", "e_self", 1)
	insertBuilderRelation(t, db, "e_self", "duplicate", "e_self", 1)

	_, data, err := BuildArtifact(context.Background(), db, "t1", "idx-self", "snapshot.json", "model-1", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	item := builderItemsByID(decodeBuilderArtifact(t, data).Items)["e_self"]
	if item.Alias || item.CanonicalID != "" {
		t.Fatalf("self alias = %+v, want non-alias with empty canonical_id", item)
	}
}

func newBuilderTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatalf("OpenRW: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db
}

func insertBuilderEntry(t *testing.T, db *store.DB, entry builderTestEntry) {
	t.Helper()
	if entry.status == "" {
		entry.status = "active"
	}
	if entry.projectID == "" {
		entry.projectID = "p1"
	}
	if entry.version == 0 {
		entry.version = 1
	}
	scope := "project:" + entry.projectID
	sourceRef := entry.path + "#" + entry.section + "~" + strconv.FormatInt(entry.blockIdx, 10)
	if _, err := db.RW().Exec(`INSERT INTO entries
		(id, tenant_id, content_hash, path, section, block_idx, quote_prefix, quote_suffix,
		 text, scope, project_id, status, source_type, version, supersedes_id, source_ref, created_seq, updated_seq)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		entry.id, "t1", entry.id, entry.path, entry.section, entry.blockIdx, entry.quotePrefix,
		entry.quoteSuffix, entry.text, scope, entry.projectID, entry.status, "formal", entry.version,
		entry.supersedesID, sourceRef, entry.createdSeq, entry.createdSeq); err != nil {
		t.Fatalf("insert entry %s: %v", entry.id, err)
	}
	chunkID := "c_" + strings.TrimPrefix(entry.id, "e_")
	if _, err := db.RW().Exec(`INSERT INTO chunks
		(chunk_id, tenant_id, text, entry_ids, project_id, scope, status) VALUES(?,?,?,?,?,?,?)`,
		chunkID, "t1", entry.text, `["`+entry.id+`"]`, entry.projectID, scope, entry.status); err != nil {
		t.Fatalf("insert chunk %s: %v", chunkID, err)
	}
	embedding := make([]byte, 8)
	binary.LittleEndian.PutUint32(embedding[0:4], math.Float32bits(1))
	if _, err := db.RW().Exec(`INSERT INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)`, chunkID, "t1", embedding, 2); err != nil {
		t.Fatalf("insert vector %s: %v", chunkID, err)
	}
}

func insertBuilderEvent(t *testing.T, db *store.DB, seq, wallTS int64) {
	t.Helper()
	if _, err := db.RW().Exec(`INSERT INTO events
		(tenant_id, seq, wall_ts, actor, payload, prev_hash, hash) VALUES(?,?,?,?,?,?,?)`,
		"t1", seq, wallTS, "tester", []byte("{}"), "", ""); err != nil {
		t.Fatalf("insert event %d: %v", seq, err)
	}
}

func insertBuilderRelation(t *testing.T, db *store.DB, fromID, relation, toID string, createdSeq int64) {
	t.Helper()
	if _, err := db.RW().Exec(`INSERT INTO relations
		(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
		"t1", fromID, relation, toID, createdSeq); err != nil {
		t.Fatalf("insert relation %s %s %s: %v", fromID, relation, toID, err)
	}
}

func decodeBuilderArtifact(t *testing.T, data []byte) snapshotArtifact {
	t.Helper()
	var artifact snapshotArtifact
	if err := json.Unmarshal(data, &artifact); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	return artifact
}

func builderItemsByID(items []Item) map[string]Item {
	byID := make(map[string]Item, len(items))
	for _, item := range items {
		byID[item.EntryID] = item
	}
	return byID
}
