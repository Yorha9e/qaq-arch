package qaqd

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

func TestDefaultKnowledgeProfileProjectionIsIdentity(t *testing.T) {
	profile := &kprofile.Snapshot{
		ProfileID:       defaultKnowledgeProfileID,
		HiddenFields:    []string{"status", "source_type", "tenant_id", "document_id"},
		ProtectedFields: []string{"status"},
		FieldMappings:   map[string]string{"source_type": "authority"},
		StatusMapping:   map[string]string{"active": "deprecated"},
	}
	raw := rawCandidateView{
		ChunkID: "chunk-1", EntryID: "entry-1", Status: "active", SourceType: "formal", TenantID: "tenant-a",
		Date: nil, CanonicalID: nil, FoldedInto: nil, MatchedBy: []string{}, ConflictWith: []string{},
	}
	representative := representativeView{
		ChunkID: "chunk-1", EntryID: "entry-1", Status: "active", SourceType: "formal", TenantID: "tenant-a",
		Date: nil, CanonicalID: nil, SupersedesID: nil, FoldedInto: nil,
		MatchedBy: []string{}, ConflictWith: []string{},
	}
	document := documentView{DocID: "doc-1", TenantID: "tenant-a", Path: "doc.md", Version: 1, NextPage: nil}
	entry := entryView{ID: "entry-1", TenantID: "tenant-a", Path: "doc.md", Status: "active", SupersedesID: nil, Date: nil}

	rawProjected, err := projectRawCandidateView(raw, profile)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rawProjected, raw) || rawProjected.projected != nil {
		t.Fatalf("default raw projection changed the view: %+v", rawProjected)
	}
	type rawJSON rawCandidateView
	wantRaw, err := json.Marshal(rawJSON(raw))
	if err != nil {
		t.Fatal(err)
	}
	gotRaw, err := json.Marshal(rawProjected)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotRaw) != string(wantRaw) {
		t.Fatalf("default raw JSON changed:\n got: %s\nwant: %s", gotRaw, wantRaw)
	}
	if !strings.Contains(string(gotRaw), `"canonical_id":null`) || !strings.Contains(string(gotRaw), `"date":null`) {
		t.Fatalf("default raw projection changed null/omitempty behavior: %s", gotRaw)
	}
	if strings.Index(string(gotRaw), `"chunk_id"`) > strings.Index(string(gotRaw), `"entry_id"`) {
		t.Fatalf("default raw projection changed field order: %s", gotRaw)
	}

	representativeProjected, err := projectRepresentativeView(representative, profile)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(representativeProjected, representative) || representativeProjected.projected != nil {
		t.Fatalf("default representative projection changed the view: %+v", representativeProjected)
	}
	type representativeJSON representativeView
	wantRepresentative, err := json.Marshal(representativeJSON(representative))
	if err != nil {
		t.Fatal(err)
	}
	gotRepresentative, err := json.Marshal(representativeProjected)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotRepresentative) != string(wantRepresentative) {
		t.Fatalf("default representative JSON changed:\n got: %s\nwant: %s", gotRepresentative, wantRepresentative)
	}
	if strings.Contains(string(gotRepresentative), `"document_id"`) || strings.Contains(string(gotRepresentative), `"current_document_version"`) {
		t.Fatalf("default representative projection changed omitempty: %s", gotRepresentative)
	}

	documentProjected, err := projectDocumentView(document, profile)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(documentProjected, document) || documentProjected.projected != nil {
		t.Fatalf("default document projection changed the view: %+v", documentProjected)
	}
	type documentJSON documentView
	wantDocument, err := json.Marshal(documentJSON(document))
	if err != nil {
		t.Fatal(err)
	}
	gotDocument, err := json.Marshal(documentProjected)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDocument) != string(wantDocument) || !strings.Contains(string(gotDocument), `"next_page":null`) {
		t.Fatalf("default document JSON changed: got %s, want %s", gotDocument, wantDocument)
	}

	entryProjected, err := projectEntryView(entry, profile)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(entryProjected, entry) || entryProjected.projected != nil {
		t.Fatalf("default entry projection changed the view: %+v", entryProjected)
	}
	type entryJSON entryView
	wantEntry, err := json.Marshal(entryJSON(entry))
	if err != nil {
		t.Fatal(err)
	}
	gotEntry, err := json.Marshal(entryProjected)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotEntry) != string(wantEntry) || !strings.Contains(string(gotEntry), `"supersedes_id":null`) || !strings.Contains(string(gotEntry), `"date":null`) {
		t.Fatalf("default entry JSON changed: got %s, want %s", gotEntry, wantEntry)
	}
}

func TestNonDefaultProjectionHidesOptionalFields(t *testing.T) {
	date := "2026-12-06"
	canonicalID := "entry-canonical"
	foldedInto := "entry-canonical"
	supersedesID := "entry-old"
	nextPage := 2
	profile := &kprofile.Snapshot{
		ProfileID:       "product_ops_v1",
		HiddenFields:    []string{"date", "canonical_id", "folded_into", "supersedes_id", "document_id", "current_document_version", "next_page"},
		ProtectedFields: []string{"tenant_id"},
	}

	raw, err := projectRawCandidateView(rawCandidateView{
		ChunkID: "chunk-1", TenantID: "tenant-a", Date: &date, CanonicalID: &canonicalID, FoldedInto: &foldedInto,
	}, profile)
	if err != nil {
		t.Fatal(err)
	}
	rawObject := marshalProjectionObject(t, raw)
	assertProjectionFieldsAbsent(t, rawObject, "date", "canonical_id", "folded_into")
	assertProjectionField(t, rawObject, "tenant_id", "tenant-a")

	representative, err := projectRepresentativeView(representativeView{
		ChunkID: "chunk-1", TenantID: "tenant-a", Date: &date, CanonicalID: &canonicalID, FoldedInto: &foldedInto,
		SupersedesID: &supersedesID, DocumentID: "doc-1", CurrentDocumentVersion: 3,
	}, profile)
	if err != nil {
		t.Fatal(err)
	}
	representativeObject := marshalProjectionObject(t, representative)
	assertProjectionFieldsAbsent(t, representativeObject, "date", "canonical_id", "folded_into", "supersedes_id", "document_id", "current_document_version")
	assertProjectionField(t, representativeObject, "tenant_id", "tenant-a")

	document, err := projectDocumentView(documentView{DocID: "doc-1", TenantID: "tenant-a", NextPage: &nextPage}, profile)
	if err != nil {
		t.Fatal(err)
	}
	documentObject := marshalProjectionObject(t, document)
	assertProjectionFieldsAbsent(t, documentObject, "next_page")
	assertProjectionField(t, documentObject, "tenant_id", "tenant-a")

	entry, err := projectEntryView(entryView{ID: "entry-1", TenantID: "tenant-a", SupersedesID: &supersedesID, Date: &date}, profile)
	if err != nil {
		t.Fatal(err)
	}
	entryObject := marshalProjectionObject(t, entry)
	assertProjectionFieldsAbsent(t, entryObject, "supersedes_id", "date")
	assertProjectionField(t, entryObject, "tenant_id", "tenant-a")
}

func TestNonDefaultProjectionProtectsFieldsAndMapsStatus(t *testing.T) {
	profile := &kprofile.Snapshot{
		ProfileID:       "product_ops_v1",
		HiddenFields:    []string{"tenant_id", "status", "source_type"},
		ProtectedFields: []string{"tenant_id", "status", "source_type"},
		FieldMappings:   map[string]string{"source_type": "authority"},
		StatusMapping:   map[string]string{"effective": "active"},
	}
	view, err := projectRepresentativeView(representativeView{
		ChunkID: "chunk-1", TenantID: "tenant-a", Status: "effective", SourceType: "formal",
	}, profile)
	if err != nil {
		t.Fatal(err)
	}
	object := marshalProjectionObject(t, view)
	assertProjectionField(t, object, "tenant_id", "tenant-a")
	assertProjectionField(t, object, "status", "effective")
	assertProjectionField(t, object, "source_type", "formal")
	assertProjectionFieldsAbsent(t, object, "authority")

	mappingProfile := &kprofile.Snapshot{
		ProfileID:     "product_ops_v1",
		FieldMappings: map[string]string{"source_type": "authority"},
		StatusMapping: map[string]string{"effective": "active"},
	}
	original := representativeView{ChunkID: "chunk-1", Status: "effective", SourceType: "formal"}
	mapped, err := projectRepresentativeView(original, mappingProfile)
	if err != nil {
		t.Fatal(err)
	}
	mappedObject := marshalProjectionObject(t, mapped)
	assertProjectionFieldsAbsent(t, mappedObject, "source_type")
	assertProjectionField(t, mappedObject, "authority", "formal")
	assertProjectionField(t, mappedObject, "status", "active")
	if original.Status != "effective" || original.SourceType != "formal" {
		t.Fatalf("projection mutated its input: %+v", original)
	}
}

func TestContentHashAliasesShareHideAndProtectRules(t *testing.T) {
	for _, hidden := range []string{"content_hash", "text_sha256"} {
		t.Run("hide "+hidden, func(t *testing.T) {
			profile := &kprofile.Snapshot{ProfileID: "product_ops_v1", HiddenFields: []string{hidden}}
			entry, err := projectEntryView(entryView{ID: "entry-1", ContentHash: "hash"}, profile)
			if err != nil {
				t.Fatal(err)
			}
			assertProjectionFieldsAbsent(t, marshalProjectionObject(t, entry), "content_hash")
			representative, err := projectRepresentativeView(representativeView{EntryID: "entry-1", TextSHA256: "hash"}, profile)
			if err != nil {
				t.Fatal(err)
			}
			assertProjectionFieldsAbsent(t, marshalProjectionObject(t, representative), "text_sha256")
		})
		t.Run("protect alias of "+hidden, func(t *testing.T) {
			protected := "text_sha256"
			if hidden == "text_sha256" {
				protected = "content_hash"
			}
			profile := &kprofile.Snapshot{
				ProfileID:       "product_ops_v1",
				HiddenFields:    []string{hidden},
				ProtectedFields: []string{protected},
				FieldMappings:   map[string]string{"content_hash": "title"},
			}
			entry, err := projectEntryView(entryView{ID: "entry-1", ContentHash: "hash"}, profile)
			if err != nil {
				t.Fatal(err)
			}
			entryObject := marshalProjectionObject(t, entry)
			assertProjectionField(t, entryObject, "content_hash", "hash")
			assertProjectionFieldsAbsent(t, entryObject, "title")
			profile.FieldMappings = map[string]string{"text_sha256": "title"}
			representative, err := projectRepresentativeView(representativeView{EntryID: "entry-1", TextSHA256: "hash"}, profile)
			if err != nil {
				t.Fatal(err)
			}
			representativeObject := marshalProjectionObject(t, representative)
			assertProjectionField(t, representativeObject, "text_sha256", "hash")
			assertProjectionFieldsAbsent(t, representativeObject, "title")
		})
	}
}

func TestProjectJSONObjectAppliesCitationRulesAndPreservesIdentityBytes(t *testing.T) {
	data := json.RawMessage(`{ "citation_id":"cite-1", "tenant_id":"tenant-a", "project_id":"p1", "entry_id":"entry-1", "chunk_id":"chunk-1", "evidence_id":"evidence-1", "source_ref":"doc.md#section~0", "content_hash":"hash", "quote_hash":"quote", "status":"effective" }`)
	identityProfile := &kprofile.Snapshot{ProfileID: defaultKnowledgeProfileID}
	got, err := projectJSONObject(data, identityProfile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("identity citation bytes changed: got %s want %s", got, data)
	}

	profile := &kprofile.Snapshot{
		ProfileID:       "product_ops_v1",
		HiddenFields:    []string{"chunk_id", "evidence_id", "text_sha256"},
		ProtectedFields: []string{"tenant_id", "project_id", "source_ref"},
		FieldMappings:   map[string]string{"entry_id": "canonical_id", "source_ref": "path"},
		StatusMapping:   map[string]string{"effective": "active"},
	}
	got, err = projectJSONObject(data, profile)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(got, &object); err != nil {
		t.Fatal(err)
	}
	assertProjectionFieldsAbsent(t, object, "chunk_id", "evidence_id", "content_hash", "entry_id", "path")
	assertProjectionField(t, object, "canonical_id", "entry-1")
	assertProjectionField(t, object, "source_ref", "doc.md#section~0")
	assertProjectionField(t, object, "tenant_id", "tenant-a")
	assertProjectionField(t, object, "project_id", "p1")
	assertProjectionField(t, object, "status", "active")
}

func TestProjectionRequiresKnowledgeProfile(t *testing.T) {
	if _, err := projectRawCandidateView(rawCandidateView{}, nil); err == nil {
		t.Fatal("raw projection accepted a nil profile")
	}
	if _, err := projectRepresentativeView(representativeView{}, nil); err == nil {
		t.Fatal("representative projection accepted a nil profile")
	}
	if _, err := projectDocumentView(documentView{}, nil); err == nil {
		t.Fatal("document projection accepted a nil profile")
	}
	if _, err := projectEntryView(entryView{}, nil); err == nil {
		t.Fatal("entry projection accepted a nil profile")
	}
}

func marshalProjectionObject(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func assertProjectionFieldsAbsent(t *testing.T, object map[string]any, fields ...string) {
	t.Helper()
	for _, field := range fields {
		if _, exists := object[field]; exists {
			t.Fatalf("projected field %q should be absent: %+v", field, object)
		}
	}
}

func assertProjectionField(t *testing.T, object map[string]any, field string, want any) {
	t.Helper()
	got, exists := object[field]
	if !exists || got != want {
		t.Fatalf("projected field %q = %#v (present=%v), want %#v", field, got, exists, want)
	}
}
