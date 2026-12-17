package kprofile

import "sort"

// canonicalFieldsV1 is a vocabulary, not an implementation-status registry.
// Product/operations fields are included now so Phase A can validate profiles
// even though their runtime projection and Timeline behavior land in Phase B.
var canonicalFieldsV1 = map[string]struct{}{
	"alias":                    {},
	"anchor_commit":            {},
	"anchor_state":             {},
	"authority":                {},
	"block_idx":                {},
	"bm25":                     {},
	"branch":                   {},
	"business_effective_at":    {},
	"campaign_status":          {},
	"canonical_id":             {},
	"changed_loc_distance":     {},
	"chat_confirmed":           {},
	"chunk_id":                 {},
	"citation_id":              {},
	"ci_status":                {},
	"code_symbols":             {},
	"codeowners":               {},
	"commit_distance":          {},
	"confirmed_at":             {},
	"conflict":                 {},
	"conflict_with":            {},
	"content_hash":             {},
	"current_document_version": {},
	"date":                     {},
	"doc_id":                   {},
	"doc_path":                 {},
	"document_id":              {},
	"effective_at":             {},
	"entity_id":                {},
	"entry_id":                 {},
	"evidence_id":              {},
	"fetch_handle":             {},
	"folded_into":              {},
	"freshness_coverage":       {},
	"head_commit":              {},
	"id":                       {},
	"matched_by":               {},
	"meeting_decision":         {},
	"mr_approved":              {},
	"next_page":                {},
	"occurred_at":              {},
	"owner":                    {},
	"page":                     {},
	"page_size":                {},
	"path":                     {},
	"profile_id":               {},
	"profile_version":          {},
	"project_id":               {},
	"qualified":                {},
	"quote":                    {},
	"quote_hash":               {},
	"rank":                     {},
	"recorded_at":              {},
	"release_distance":         {},
	"repo":                     {},
	"rrf":                      {},
	"scope":                    {},
	"section":                  {},
	"sim":                      {},
	"source_ref":               {},
	"source_type":              {},
	"status":                   {},
	"superseded_at":            {},
	"supersedes_id":            {},
	"tenant_id":                {},
	"text":                     {},
	"text_sha256":              {},
	"text_truncated":           {},
	"timeline_coverage":        {},
	"title":                    {},
	"total_pages":              {},
	"topic_key":                {},
	"version":                  {},
}

// IsCanonicalField reports whether field is in the v1 canonical vocabulary.
func IsCanonicalField(field string) bool {
	_, ok := canonicalFieldsV1[field]
	return ok
}

// IsCanonicalFieldV1 is an explicit-version alias for IsCanonicalField.
func IsCanonicalFieldV1(field string) bool {
	return IsCanonicalField(field)
}

// CanonicalFields returns a sorted copy of the v1 canonical vocabulary.
func CanonicalFields() []string {
	fields := make([]string, 0, len(canonicalFieldsV1))
	for field := range canonicalFieldsV1 {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	return fields
}
