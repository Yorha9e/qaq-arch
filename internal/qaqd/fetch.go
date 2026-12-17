package qaqd

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

type fetchEvidenceRequest struct {
	SchemaVersion string               `json:"schema_version"`
	Context       *requestContextInput `json:"context"`
	EvidenceID    *string              `json:"evidence_id"`
	FetchHandle   *string              `json:"fetch_handle"`
}

type fetchEvidenceHTTPResponse struct {
	SchemaVersion string          `json:"schema_version"`
	Context       json.RawMessage `json:"context"`
	Evidence      json.RawMessage `json:"evidence"`
	Citation      json.RawMessage `json:"citation"`
}

func (s *Server) handleFetchEvidence(w http.ResponseWriter, r *http.Request) {
	var input fetchEvidenceRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	selectors := 0
	if input.EvidenceID != nil {
		selectors++
	}
	if input.FetchHandle != nil {
		selectors++
	}
	if selectors != 1 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "exactly one of evidence_id or fetch_handle is required"))
		return
	}
	if input.EvidenceID != nil && !identifierPattern.MatchString(*input.EvidenceID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid evidence_id"))
		return
	}
	if input.FetchHandle != nil && !fetchHandlePattern.MatchString(*input.FetchHandle) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid fetch_handle"))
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
		FetchHandle:               input.FetchHandle,
		Visibility:                visibility,
		SchemaVersion:             SchemaVersion,
		FetchEvidenceTextMaxChars: int32(snapshot.FetchEvidenceTextMaxChars),
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapIndexError(err))
		return
	}
	if response == nil || response.Evidence == nil || response.Citation == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned an incomplete evidence response"))
		return
	}
	if response.Evidence.TenantId != requestContext.TenantId || !claims.CanSee(response.Evidence.Scope, response.Evidence.ProjectId) || response.Citation.TenantId != requestContext.TenantId {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned unauthorized evidence"))
		return
	}
	setTraceFetchEvidence(r.Context(), response)
	contextJSON, err := marshalProto(requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	evidenceView, err := projectRepresentativeView(representativeFromProto(response.Evidence), profileSnapshot)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "project evidence view"))
		return
	}
	evidenceJSON, err := json.Marshal(evidenceView)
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
	writeJSON(w, http.StatusOK, fetchEvidenceHTTPResponse{
		SchemaVersion: SchemaVersion,
		Context:       contextJSON,
		Evidence:      evidenceJSON,
		Citation:      citationJSON,
	})
}

type fetchDocumentRequest struct {
	SchemaVersion string               `json:"schema_version"`
	Context       *requestContextInput `json:"context"`
	DocID         *string              `json:"doc_id"`
	Path          *string              `json:"path"`
	Version       *int64               `json:"version"`
	Page          *int                 `json:"page"`
	PageSize      *int                 `json:"page_size"`
}

type fetchDocumentHTTPResponse struct {
	SchemaVersion string          `json:"schema_version"`
	Context       json.RawMessage `json:"context"`
	Document      documentView    `json:"document"`
}

type documentView struct {
	DocID         string `json:"doc_id"`
	TenantID      string `json:"tenant_id"`
	ProjectID     string `json:"project_id"`
	Path          string `json:"path"`
	Version       int64  `json:"version"`
	Page          int    `json:"page"`
	PageSize      int    `json:"page_size"`
	TotalPages    int    `json:"total_pages"`
	Text          string `json:"text"`
	TextSHA256    string `json:"text_sha256"`
	TextTruncated bool   `json:"text_truncated"`
	NextPage      *int   `json:"next_page"`
	projected     map[string]any
}

func (s *Server) handleFetchDocument(w http.ResponseWriter, r *http.Request) {
	var input fetchDocumentRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	if (input.DocID == nil) == (input.Path == nil) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "exactly one of doc_id or path is required"))
		return
	}
	if input.DocID != nil && !identifierPattern.MatchString(*input.DocID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid doc_id"))
		return
	}
	if input.Path != nil && (strings.TrimSpace(*input.Path) == "" || input.Version == nil) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "path requires version"))
		return
	}
	if input.Version != nil && *input.Version < 1 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "version must be positive"))
		return
	}
	page := 1
	if input.Page != nil {
		page = *input.Page
	}
	if page < 1 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "page must be positive"))
		return
	}
	requestContext, snapshot, profileSnapshot, err := s.buildContextWithProfile(r.Context(), input.Context, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	pageSize := snapshot.FetchDocumentPageSize
	if input.PageSize != nil {
		if *input.PageSize < 1 || *input.PageSize > snapshot.FetchDocumentPageSize {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "page_size must be positive and cannot exceed policy"))
			return
		}
		pageSize = *input.PageSize
	}
	if pageSize < 1 || pageSize > 1000 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "page_size must be between 1 and 1000"))
		return
	}
	effectivePageSize := pageSize
	if snapshot.FetchDocumentTextMaxChars > 0 && snapshot.FetchDocumentTextMaxChars < effectivePageSize {
		effectivePageSize = snapshot.FetchDocumentTextMaxChars
	}
	if s.index == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index client is not configured"))
		return
	}

	request := &indexv1.FetchDocumentRequest{
		Context:                   requestContext,
		Version:                   input.Version,
		SchemaVersion:             SchemaVersion,
		FetchDocumentTextMaxChars: int32(snapshot.FetchDocumentTextMaxChars),
		FetchDocumentPageSize:     int32(pageSize),
	}
	if input.DocID != nil {
		request.Document = &indexv1.FetchDocumentRequest_DocId{DocId: *input.DocID}
	} else {
		request.Document = &indexv1.FetchDocumentRequest_Path{Path: *input.Path}
	}
	if page > 1 {
		docID := ""
		version := input.Version
		if input.DocID != nil {
			docID = *input.DocID
		}
		if docID == "" || version == nil {
			first, err := s.index.FetchDocument(r.Context(), request)
			if err != nil {
				apierr.WriteHTTP(w, requestID(r.Context()), mapIndexError(err))
				return
			}
			if first == nil {
				apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned an empty document response"))
				return
			}
			docID = first.DocId
			version = first.Version
			if first.PageSize > 0 {
				effectivePageSize = int(first.PageSize)
			}
		}
		if version == nil {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index document has no version"))
			return
		}
		request.PageToken = makeDocumentPageToken(requestContext.TenantId, docID, *version, (page-1)*effectivePageSize)
	}
	response, err := s.index.FetchDocument(r.Context(), request)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapIndexError(err))
		return
	}
	if response == nil || response.Version == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned an incomplete document response"))
		return
	}
	if response.Context != nil && response.Context.TenantId != requestContext.TenantId {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index document tenant mismatch"))
		return
	}
	claims, _ := transport.ClaimsFromContext(r.Context())
	if !claims.CanSee(response.Scope, response.ProjectId) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned an unauthorized document"))
		return
	}
	if requestContext.ProjectId != "" && response.ProjectId != requestContext.ProjectId {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index document project mismatch"))
		return
	}
	setTraceFetchDocument(r.Context(), response)
	actualPageSize := int(response.PageSize)
	if actualPageSize <= 0 {
		actualPageSize = effectivePageSize
	}
	totalPages := 0
	if effectivePageSize > 0 {
		totalPages = int((response.TotalChars + int64(effectivePageSize) - 1) / int64(effectivePageSize))
	}
	var nextPage *int
	if response.NextPageToken != "" {
		value := page + 1
		nextPage = &value
	}
	contextJSON, err := marshalProto(requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	document := documentView{
		DocID:         response.DocId,
		TenantID:      requestContext.TenantId,
		ProjectID:     response.ProjectId,
		Path:          response.Path,
		Version:       *response.Version,
		Page:          page,
		PageSize:      actualPageSize,
		TotalPages:    totalPages,
		Text:          response.Text,
		TextSHA256:    response.TextSha256,
		TextTruncated: response.TextTruncated,
		NextPage:      nextPage,
	}
	document, err = projectDocumentView(document, profileSnapshot)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "project document view"))
		return
	}
	writeJSON(w, http.StatusOK, fetchDocumentHTTPResponse{
		SchemaVersion: SchemaVersion,
		Context:       contextJSON,
		Document:      document,
	})
}

func makeDocumentPageToken(tenantID, docID string, version int64, offset int) string {
	raw := strings.Join([]string{tenantID, docID, strconv.FormatInt(version, 10), strconv.Itoa(offset)}, "\x00")
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}
