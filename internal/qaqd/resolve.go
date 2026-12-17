package qaqd

import (
	"encoding/json"
	"errors"
	"net/http"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

type resolveRequest struct {
	SchemaVersion string               `json:"schema_version"`
	Context       *requestContextInput `json:"context"`
	EvidenceID    *string              `json:"evidence_id"`
	EntryID       *string              `json:"entry_id"`
	Version       *int64               `json:"version"`
	SourceRef     *string              `json:"source_ref"`
	Quote         string               `json:"quote"`
}

type resolveHTTPResponse struct {
	SchemaVersion string          `json:"schema_version"`
	Context       json.RawMessage `json:"context"`
	Citation      json.RawMessage `json:"citation"`
	Entry         *entryView      `json:"entry"`
	Quote         string          `json:"quote"`
	State         string          `json:"state"`
}

type legacyResolveHTTPResponse struct {
	Entry *legacyEntryView `json:"entry"`
	Quote string           `json:"quote"`
	State string           `json:"state"`
}

type entryView struct {
	ID           string  `json:"id"`
	TenantID     string  `json:"tenant_id"`
	Path         string  `json:"path"`
	Section      string  `json:"section"`
	BlockIdx     int     `json:"block_idx"`
	Text         string  `json:"text"`
	Scope        string  `json:"scope"`
	ProjectID    string  `json:"project_id"`
	Status       string  `json:"status"`
	SourceType   string  `json:"source_type"`
	Version      int64   `json:"version"`
	SupersedesID *string `json:"supersedes_id"`
	SourceRef    string  `json:"source_ref"`
	Date         *string `json:"date"`
	ContentHash  string  `json:"content_hash"`
	projected    map[string]any
}

type legacyEntryView struct {
	ID           string  `json:"id"`
	Path         string  `json:"path"`
	Section      string  `json:"section"`
	BlockIdx     int     `json:"block_idx"`
	Text         string  `json:"text"`
	Scope        string  `json:"scope"`
	ProjectID    string  `json:"project_id"`
	Status       string  `json:"status"`
	SourceType   string  `json:"source_type"`
	Version      int64   `json:"version"`
	SupersedesID *string `json:"supersedes_id,omitempty"`
	SourceRef    string  `json:"source_ref"`
	projected    map[string]any
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var input resolveRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	selectors := 0
	for _, present := range []bool{input.EvidenceID != nil, input.EntryID != nil, input.SourceRef != nil} {
		if present {
			selectors++
		}
	}
	if selectors != 1 || (input.EntryID != nil && input.Version == nil) || (input.EntryID == nil && input.Version != nil) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "exactly one evidence selector is required; entry_id requires version"))
		return
	}
	if input.EvidenceID != nil && !identifierPattern.MatchString(*input.EvidenceID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid evidence_id"))
		return
	}
	if input.EntryID != nil && !identifierPattern.MatchString(*input.EntryID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid entry_id"))
		return
	}
	if input.Version != nil && *input.Version < 1 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "version must be positive"))
		return
	}
	if input.SourceRef != nil && !sourceRefPattern.MatchString(*input.SourceRef) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid source_ref"))
		return
	}
	requestContext, snapshot, profileSnapshot, err := s.buildContextWithProfile(r.Context(), input.Context, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	claims, _ := transport.ClaimsFromContext(r.Context())
	visibility, err := buildVisibility(claims, requestContext, nil)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.index == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index client is not configured"))
		return
	}
	response, err := s.index.FetchEvidence(r.Context(), &indexv1.FetchEvidenceRequest{
		Context:                   requestContext,
		EvidenceId:                input.EvidenceID,
		EntryId:                   input.EntryID,
		Version:                   input.Version,
		SourceRef:                 input.SourceRef,
		ResolveQuote:              &input.Quote,
		Visibility:                visibility,
		SchemaVersion:             SchemaVersion,
		FetchEvidenceTextMaxChars: int32(snapshot.FetchEvidenceTextMaxChars),
	})
	if err != nil {
		var known *apierr.Error
		if errors.As(err, &known) && known.Code == apierr.CodeNotFound {
			writeUnresolved(w, requestContext, input, profileSnapshot)
			return
		}
		apierr.WriteHTTP(w, requestID(r.Context()), mapIndexError(err))
		return
	}
	if response == nil || response.Evidence == nil || response.Citation == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned an incomplete resolve response"))
		return
	}
	if response.Evidence.TenantId != requestContext.TenantId || !claims.CanSee(response.Evidence.Scope, response.Evidence.ProjectId) || response.Citation.TenantId != requestContext.TenantId {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned unauthorized evidence"))
		return
	}
	contextJSON, err := marshalProto(requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	citationJSON, err := marshalProto(response.Citation)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	citationJSON, err = projectJSONObject(citationJSON, profileSnapshot)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "project citation view"))
		return
	}
	entry := entryFromRepresentative(response.Evidence)
	state, ok := resolveState(response.Evidence)
	if !ok {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned an invalid resolve state"))
		return
	}
	setTraceResolve(r.Context(), response, state)
	quote := projectResolveQuote(response.Evidence.Text, profileSnapshot)
	if input.Context == nil {
		legacyEntry := legacyEntryView{
			ID: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: entry.BlockIdx,
			Text: entry.Text, Scope: entry.Scope, ProjectID: entry.ProjectID, Status: entry.Status,
			SourceType: entry.SourceType, Version: entry.Version, SupersedesID: entry.SupersedesID,
			SourceRef: entry.SourceRef,
		}
		legacyEntry, err = projectLegacyEntryView(legacyEntry, profileSnapshot)
		if err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "project legacy resolve entry view"))
			return
		}
		writeJSON(w, http.StatusOK, legacyResolveHTTPResponse{
			Entry: &legacyEntry,
			Quote: quote,
			State: state,
		})
		return
	}
	entry, err = projectEntryView(entry, profileSnapshot)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "project resolve entry view"))
		return
	}
	writeJSON(w, http.StatusOK, resolveHTTPResponse{
		SchemaVersion: SchemaVersion,
		Context:       contextJSON,
		Citation:      citationJSON,
		Entry:         &entry,
		Quote:         quote,
		State:         state,
	})
}

func writeUnresolved(w http.ResponseWriter, requestContext *commonv1.RequestContext, input resolveRequest, profile *kprofile.Snapshot) {
	quote := projectResolveQuote(input.Quote, profile)
	if input.Context == nil {
		writeJSON(w, http.StatusOK, legacyResolveHTTPResponse{Entry: nil, Quote: quote, State: "unresolved"})
		return
	}
	contextJSON, err := marshalProto(requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestContext.RequestId, err)
		return
	}
	writeJSON(w, http.StatusOK, resolveHTTPResponse{
		SchemaVersion: SchemaVersion,
		Context:       contextJSON,
		Citation:      json.RawMessage("null"),
		Entry:         nil,
		Quote:         quote,
		State:         "unresolved",
	})
}

func entryFromRepresentative(representative *indexv1.Representative) entryView {
	path, section, blockIdx, _ := parseSourceRef(representative.SourceRef)
	contentHash := representative.TextSha256
	if contentHash == "" {
		contentHash = sha256Hex(representative.Text)
	}
	var date *string
	if representative.Date != "" {
		value := representative.Date
		date = &value
	}
	return entryView{
		ID:           representative.EntryId,
		TenantID:     representative.TenantId,
		Path:         path,
		Section:      section,
		BlockIdx:     blockIdx,
		Text:         representative.Text,
		Scope:        representative.Scope,
		ProjectID:    representative.ProjectId,
		Status:       representative.Status,
		SourceType:   representative.SourceType,
		Version:      representative.Version,
		SupersedesID: nullableString(representative.SupersedesId),
		SourceRef:    representative.SourceRef,
		Date:         date,
		ContentHash:  contentHash,
	}
}

func resolveState(representative *indexv1.Representative) (string, bool) {
	switch representative.AnchorState {
	case "resolved", "drifted", "unresolved":
		return representative.AnchorState, true
	default:
		return "", false
	}
}
