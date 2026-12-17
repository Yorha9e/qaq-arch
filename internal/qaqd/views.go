package qaqd

import (
	"encoding/json"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

type rawCandidateView struct {
	ChunkID      string   `json:"chunk_id"`
	EntryID      string   `json:"entry_id"`
	EvidenceID   string   `json:"evidence_id"`
	Rank         int32    `json:"rank"`
	Sim          float64  `json:"sim"`
	RRF          float64  `json:"rrf"`
	BM25         float64  `json:"bm25"`
	MatchedBy    []string `json:"matched_by"`
	Qualified    bool     `json:"qualified"`
	Status       string   `json:"status"`
	Version      int64    `json:"version"`
	Date         *string  `json:"date"`
	SourceType   string   `json:"source_type"`
	Scope        string   `json:"scope"`
	ProjectID    string   `json:"project_id"`
	TenantID     string   `json:"tenant_id"`
	SourceRef    string   `json:"source_ref"`
	CanonicalID  *string  `json:"canonical_id"`
	Alias        bool     `json:"alias"`
	FoldedInto   *string  `json:"folded_into"`
	Conflict     bool     `json:"conflict"`
	ConflictWith []string `json:"conflict_with"`
	AnchorState  string   `json:"anchor_state"`
	projected    map[string]any
}

type representativeView struct {
	ChunkID                string   `json:"chunk_id"`
	EntryID                string   `json:"entry_id"`
	EvidenceID             string   `json:"evidence_id"`
	Rank                   int32    `json:"rank"`
	Text                   string   `json:"text"`
	TextTruncated          bool     `json:"text_truncated"`
	TextSHA256             string   `json:"text_sha256"`
	FetchHandle            string   `json:"fetch_handle"`
	Sim                    float64  `json:"sim"`
	RRF                    float64  `json:"rrf"`
	BM25                   float64  `json:"bm25"`
	MatchedBy              []string `json:"matched_by"`
	Qualified              bool     `json:"qualified"`
	Status                 string   `json:"status"`
	Version                int64    `json:"version"`
	Date                   *string  `json:"date"`
	SourceType             string   `json:"source_type"`
	Scope                  string   `json:"scope"`
	ProjectID              string   `json:"project_id"`
	TenantID               string   `json:"tenant_id"`
	SourceRef              string   `json:"source_ref"`
	CanonicalID            *string  `json:"canonical_id"`
	SupersedesID           *string  `json:"supersedes_id"`
	Alias                  bool     `json:"alias"`
	FoldedInto             *string  `json:"folded_into"`
	Conflict               bool     `json:"conflict"`
	ConflictWith           []string `json:"conflict_with"`
	AnchorState            string   `json:"anchor_state"`
	DocumentID             string   `json:"document_id,omitempty"`
	CurrentDocumentVersion int64    `json:"current_document_version,omitempty"`
	projected              map[string]any
}

func rawCandidateFromProto(candidate *indexv1.RawCandidate) rawCandidateView {
	return rawCandidateView{
		ChunkID: candidate.ChunkId, EntryID: candidate.EntryId, EvidenceID: candidate.EvidenceId,
		Rank: candidate.Rank, Sim: candidate.Sim, RRF: candidate.Rrf, BM25: candidate.Bm25,
		MatchedBy: nonNilStrings(candidate.MatchedBy), Qualified: candidate.Qualified,
		Status: candidate.Status, Version: candidate.Version, Date: nullableString(candidate.Date),
		SourceType: candidate.SourceType, Scope: candidate.Scope, ProjectID: candidate.ProjectId,
		TenantID: candidate.TenantId, SourceRef: candidate.SourceRef, CanonicalID: nullableString(candidate.CanonicalId),
		Alias: candidate.Alias, FoldedInto: nullableString(candidate.FoldedInto), Conflict: candidate.Conflict,
		ConflictWith: nonNilStrings(candidate.ConflictWith), AnchorState: candidate.AnchorState,
	}
}

func representativeFromProto(representative *indexv1.Representative) representativeView {
	textHash := representative.TextSha256
	if textHash == "" {
		textHash = sha256Hex(representative.Text)
	}
	return representativeView{
		ChunkID: representative.ChunkId, EntryID: representative.EntryId, EvidenceID: representative.EvidenceId,
		Rank: representative.Rank, Text: representative.Text, TextTruncated: representative.TextTruncated,
		TextSHA256: textHash, FetchHandle: representative.FetchHandle, Sim: representative.Sim,
		RRF: representative.Rrf, BM25: representative.Bm25, MatchedBy: nonNilStrings(representative.MatchedBy),
		Qualified: representative.Qualified, Status: representative.Status, Version: representative.Version,
		Date: nullableString(representative.Date), SourceType: representative.SourceType, Scope: representative.Scope,
		ProjectID: representative.ProjectId, TenantID: representative.TenantId, SourceRef: representative.SourceRef,
		CanonicalID: nullableString(representative.CanonicalId), SupersedesID: nullableString(representative.SupersedesId),
		Alias:      representative.Alias,
		FoldedInto: nullableString(representative.FoldedInto), Conflict: representative.Conflict,
		ConflictWith: nonNilStrings(representative.ConflictWith), AnchorState: representative.AnchorState,
		DocumentID: representative.DocumentId, CurrentDocumentVersion: representative.CurrentDocumentVersion,
	}
}

func nullableString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return append([]string(nil), values...)
}

func marshalRawCandidates(candidates []*indexv1.RawCandidate) (json.RawMessage, error) {
	views := make([]rawCandidateView, 0, len(candidates))
	for _, candidate := range candidates {
		views = append(views, rawCandidateFromProto(candidate))
	}
	encoded, err := json.Marshal(views)
	return json.RawMessage(encoded), err
}

func marshalRepresentatives(representatives []*indexv1.Representative) (json.RawMessage, error) {
	views := make([]representativeView, 0, len(representatives))
	for _, representative := range representatives {
		views = append(views, representativeFromProto(representative))
	}
	encoded, err := json.Marshal(views)
	return json.RawMessage(encoded), err
}
