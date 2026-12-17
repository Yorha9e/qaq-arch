package kprofile

import (
	"reflect"
	"sort"
	"testing"
)

func TestCanonicalV1RegistryIncludesPhaseBFields(t *testing.T) {
	for _, field := range []string{
		"recorded_at", "occurred_at", "confirmed_at", "effective_at", "superseded_at",
		"entity_id", "topic_key", "owner", "authority",
		"text", "text_sha256", "fetch_handle", "document_id", "current_document_version",
		"next_page", "chunk_id", "entry_id", "evidence_id", "matched_by", "citation_id",
		"quote_hash", "id", "path", "section", "block_idx", "doc_id", "page", "page_size",
		"total_pages", "rank", "sim", "rrf", "bm25", "qualified", "text_truncated", "supersedes_id",
	} {
		if !IsCanonicalFieldV1(field) {
			t.Fatalf("canonical v1 registry is missing %q", field)
		}
	}
	for _, field := range []string{"credit", "trust_score", "freshness_score"} {
		if IsCanonicalField(field) {
			t.Fatalf("final score %q must not be a canonical mapping target", field)
		}
	}
}

func TestCanonicalFieldsReturnsSortedCopy(t *testing.T) {
	fields := CanonicalFields()
	if !sort.StringsAreSorted(fields) {
		t.Fatal("canonical fields are not sorted")
	}
	if len(fields) == 0 {
		t.Fatal("canonical field registry is empty")
	}
	original := append([]string(nil), fields...)
	fields[0] = "mutated"
	if again := CanonicalFields(); !reflect.DeepEqual(again, original) {
		t.Fatal("caller mutation changed the canonical field registry")
	}
}
