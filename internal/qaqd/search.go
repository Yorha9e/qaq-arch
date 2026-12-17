package qaqd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc/status"
)

type visibilityInput struct {
	IncludeGlobal *bool    `json:"include_global"`
	ProjectIDs    []string `json:"project_ids"`
	OrgIDs        []string `json:"org_ids"`
	scopes        []string
}

type searchRequest struct {
	SchemaVersion        string               `json:"schema_version"`
	Context              *requestContextInput `json:"context"`
	QueryText            string               `json:"query_text"`
	K                    *int                 `json:"k"`
	IncludeRawCandidates bool                 `json:"include_raw_candidates"`
	IndexVersion         *string              `json:"index_version"`
	Visibility           *visibilityInput     `json:"visibility"`
}

type searchHTTPResponse struct {
	SchemaVersion   string          `json:"schema_version"`
	Context         json.RawMessage `json:"context"`
	IndexVersion    string          `json:"index_version"`
	PolicyVersion   string          `json:"policy_version"`
	SnapshotFactSeq int64           `json:"snapshot_fact_seq"`
	PoolSize        int32           `json:"pool_size"`
	Folded          int32           `json:"folded"`
	RawCandidates   json.RawMessage `json:"raw_candidates"`
	Representatives json.RawMessage `json:"representatives"`
	EvidenceBundle  evidenceBundle  `json:"evidence_bundle"`
}

type evidenceBundle struct {
	SchemaVersion string          `json:"schema_version"`
	RequestID     string          `json:"request_id"`
	TraceID       string          `json:"trace_id"`
	TenantID      string          `json:"tenant_id"`
	ProjectID     string          `json:"project_id"`
	PolicyID      string          `json:"policy_id"`
	PolicyVersion string          `json:"policy_version"`
	ConfigHash    string          `json:"config_hash"`
	IndexVersion  string          `json:"index_version"`
	Evidence      json.RawMessage `json:"evidence"`
	Citations     json.RawMessage `json:"citations"`
	PoolSize      int32           `json:"pool_size"`
	Folded        int32           `json:"folded"`
}

type searchResult struct {
	HTTP     *searchHTTPResponse
	Proto    *indexv1.SearchResponse
	Snapshot *policy.Snapshot
	Profile  *kprofile.Snapshot
	Context  *commonv1.RequestContext
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	var input searchRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	result, err := s.search(r.Context(), input)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := projectSearchResult(result); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "project search response"))
		return
	}
	writeJSON(w, http.StatusOK, result.HTTP)
}

func (s *Server) search(ctx context.Context, input searchRequest) (*searchResult, error) {
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		return nil, err
	}
	if input.Context == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "context is required")
	}
	if err := validateQuery(input.QueryText); err != nil {
		return nil, err
	}
	if input.K != nil && (*input.K < 1 || *input.K > 100) {
		return nil, apierr.New(apierr.CodeBadRequest, "k must be between 1 and 100")
	}
	if input.IndexVersion != nil && !identifierPattern.MatchString(*input.IndexVersion) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid index_version")
	}

	requestContext, snapshot, profileSnapshot, err := s.buildContextWithProfile(ctx, input.Context, "", "")
	if err != nil {
		return nil, err
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	visibility, err := buildVisibility(claims, requestContext, input.Visibility)
	if err != nil {
		return nil, err
	}
	k := snapshot.TopK
	if input.K != nil {
		k = *input.K
	}
	if s.embedder == nil {
		return nil, dependencyError(apierr.CodeEmbeddingUnavailable, "embedder is not configured")
	}
	vector, err := s.embedder.Embed(ctx, input.QueryText)
	if err != nil {
		return nil, mapEmbeddingError(err)
	}
	if len(vector) != s.embedder.Dimension() || s.embedder.Dimension() <= 0 {
		return nil, apierr.New(apierr.CodeEmbeddingUnavailable, "embedding dimension mismatch")
	}
	if s.index == nil {
		return nil, dependencyError(apierr.CodeIndexUnavailable, "index client is not configured")
	}

	policyProto := snapshot.ToProto()
	request := &indexv1.SearchRequest{
		Context:                  requestContext,
		QueryText:                input.QueryText,
		QueryVec:                 vector,
		EmbeddingModel:           s.embedder.Model(),
		Dimension:                int32(s.embedder.Dimension()),
		PolicyId:                 snapshot.PolicyID,
		PolicyVersion:            snapshot.PolicyVersion,
		ConfigHash:               snapshot.ConfigHash,
		RecallPolicy:             policyProto.RecallPolicy,
		MinSim:                   &snapshot.MinSim,
		Visibility:               visibility,
		IndexVersion:             input.IndexVersion,
		K:                        int32(k),
		IncludeRawCandidates:     input.IncludeRawCandidates,
		SearchInlineTextMaxChars: int32(snapshot.SearchInlineTextMaxChars),
		SchemaVersion:            SchemaVersion,
	}
	response, err := s.index.Search(ctx, request)
	if err != nil {
		return nil, mapIndexError(err)
	}
	if response == nil {
		return nil, apierr.New(apierr.CodeIndexUnavailable, "index returned an empty response")
	}
	if err := validateSearchResponse(response, requestContext, claims, snapshot, visibility); err != nil {
		return nil, err
	}

	citations := make([]*commonv1.CitationEnvelope, 0, len(response.Representatives))
	citationIDs := make([]string, 0, len(response.Representatives))
	for _, representative := range response.Representatives {
		citation := citationFor(representative)
		citations = append(citations, citation)
		citationIDs = append(citationIDs, citation.CitationId)
	}
	contextJSON, err := marshalProto(requestContext)
	if err != nil {
		return nil, err
	}
	rawJSON, err := marshalRawCandidates(response.RawCandidates)
	if err != nil {
		return nil, err
	}
	representativesJSON, err := marshalRepresentatives(response.Representatives)
	if err != nil {
		return nil, err
	}
	citationsJSON, err := marshalProtoSlice(citations)
	if err != nil {
		return nil, err
	}
	setTraceSearch(ctx, response, k, s.embedder.Model(), s.embedder.Dimension(), citationIDs)
	bundle := evidenceBundle{
		SchemaVersion: SchemaVersion,
		RequestID:     requestContext.RequestId,
		TraceID:       requestContext.TraceId,
		TenantID:      requestContext.TenantId,
		ProjectID:     requestContext.ProjectId,
		PolicyID:      snapshot.PolicyID,
		PolicyVersion: snapshot.PolicyVersion,
		ConfigHash:    snapshot.ConfigHash,
		IndexVersion:  response.IndexVersion,
		Evidence:      representativesJSON,
		Citations:     citationsJSON,
		PoolSize:      response.PoolSize,
		Folded:        response.Folded,
	}
	httpResponse := &searchHTTPResponse{
		SchemaVersion:   SchemaVersion,
		Context:         contextJSON,
		IndexVersion:    response.IndexVersion,
		PolicyVersion:   response.PolicyVersion,
		SnapshotFactSeq: response.SnapshotFactSeq,
		PoolSize:        response.PoolSize,
		Folded:          response.Folded,
		RawCandidates:   rawJSON,
		Representatives: representativesJSON,
		EvidenceBundle:  bundle,
	}
	return &searchResult{HTTP: httpResponse, Proto: response, Snapshot: snapshot, Profile: profileSnapshot, Context: requestContext}, nil
}

func buildVisibility(claims identity.Claims, requestContext *commonv1.RequestContext, input *visibilityInput) (*commonv1.VisibilityContext, error) {
	visibility := &commonv1.VisibilityContext{IncludeGlobal: true}
	if !claims.AllAccess {
		visibility.ProjectIds = append([]string(nil), claims.Projects...)
		visibility.OrgIds = append([]string(nil), claims.Orgs...)
		visibility.Scopes = []string{"global"}
		for _, projectID := range claims.Projects {
			visibility.Scopes = append(visibility.Scopes, "project:"+projectID)
		}
		for _, orgID := range claims.Orgs {
			visibility.Scopes = append(visibility.Scopes, "org:"+orgID)
		}
	}
	if input == nil {
		return visibility, nil
	}
	if input.IncludeGlobal != nil {
		visibility.IncludeGlobal = *input.IncludeGlobal
	}
	for _, scope := range input.scopes {
		switch {
		case scope == "global":
		case strings.HasPrefix(scope, "project:"):
			if !claims.CanSee(scope, strings.TrimPrefix(scope, "project:")) {
				return nil, apierr.New(apierr.CodeForbidden, "visibility scope access denied")
			}
		case strings.HasPrefix(scope, "org:"):
			if !claims.CanSee(scope, requestContext.ProjectId) {
				return nil, apierr.New(apierr.CodeForbidden, "visibility scope access denied")
			}
		default:
			return nil, apierr.New(apierr.CodeBadRequest, "invalid visibility scope")
		}
	}
	if len(input.scopes) > 0 {
		visibility.Scopes = append([]string(nil), input.scopes...)
	}

	seenProjects := make(map[string]struct{}, len(input.ProjectIDs))
	for _, projectID := range input.ProjectIDs {
		if !identifierPattern.MatchString(projectID) {
			return nil, apierr.New(apierr.CodeBadRequest, "invalid visibility project_id")
		}
		if _, exists := seenProjects[projectID]; exists {
			return nil, apierr.New(apierr.CodeBadRequest, "duplicate visibility project_id")
		}
		seenProjects[projectID] = struct{}{}
		if !claims.CanSee("project:"+projectID, projectID) {
			return nil, apierr.New(apierr.CodeForbidden, "visibility project access denied")
		}
		if requestContext.ProjectId != "" && requestContext.ProjectId != projectID {
			return nil, apierr.New(apierr.CodeBadRequest, "visibility project_id conflicts with context")
		}
	}
	if len(input.ProjectIDs) > 0 {
		visibility.ProjectIds = intersectStrings(visibility.ProjectIds, input.ProjectIDs)
		if !claims.AllAccess && len(visibility.ProjectIds) == 0 {
			return nil, apierr.New(apierr.CodeForbidden, "visibility project access denied")
		}
	}

	seenOrgs := make(map[string]struct{}, len(input.OrgIDs))
	for _, orgID := range input.OrgIDs {
		if !identifierPattern.MatchString(orgID) {
			return nil, apierr.New(apierr.CodeBadRequest, "invalid visibility org_id")
		}
		if _, exists := seenOrgs[orgID]; exists {
			return nil, apierr.New(apierr.CodeBadRequest, "duplicate visibility org_id")
		}
		seenOrgs[orgID] = struct{}{}
		if !claims.CanSee("org:"+orgID, requestContext.ProjectId) {
			return nil, apierr.New(apierr.CodeForbidden, "visibility organization access denied")
		}
		if requestContext.OrgId != "" && requestContext.OrgId != orgID {
			return nil, apierr.New(apierr.CodeBadRequest, "visibility org_id conflicts with context")
		}
	}
	if len(input.OrgIDs) > 0 {
		visibility.OrgIds = intersectStrings(visibility.OrgIds, input.OrgIDs)
		if !claims.AllAccess && len(visibility.OrgIds) == 0 {
			return nil, apierr.New(apierr.CodeForbidden, "visibility organization access denied")
		}
	}
	return visibility, nil
}

func intersectStrings(allowed, requested []string) []string {
	if len(allowed) == 0 {
		return append([]string(nil), requested...)
	}
	seen := make(map[string]struct{}, len(allowed))
	for _, value := range allowed {
		seen[value] = struct{}{}
	}
	result := make([]string, 0, len(requested))
	for _, value := range requested {
		if _, ok := seen[value]; ok {
			result = append(result, value)
		}
	}
	return result
}

func validateSearchResponse(response *indexv1.SearchResponse, requestContext *commonv1.RequestContext, claims identity.Claims, snapshot *policy.Snapshot, visibility *commonv1.VisibilityContext) error {
	if response.Context != nil {
		if response.Context.TenantId != requestContext.TenantId || response.Context.ProjectId != requestContext.ProjectId || response.Context.OrgId != requestContext.OrgId {
			return apierr.New(apierr.CodeIndexUnavailable, "index response context mismatch")
		}
	}
	if response.PolicyVersion != "" && response.PolicyVersion != snapshot.PolicyVersion {
		return apierr.New(apierr.CodeIndexUnavailable, "index response policy version mismatch")
	}
	for _, candidate := range response.RawCandidates {
		if candidate == nil || candidate.TenantId != requestContext.TenantId || !claims.CanSee(candidate.Scope, candidate.ProjectId) || !visibleByFilter(candidate.Scope, candidate.ProjectId, visibility) {
			return apierr.New(apierr.CodeIndexUnavailable, "index returned an unauthorized raw candidate")
		}
	}
	for _, representative := range response.Representatives {
		if representative == nil || representative.TenantId != requestContext.TenantId || !claims.CanSee(representative.Scope, representative.ProjectId) || !visibleByFilter(representative.Scope, representative.ProjectId, visibility) {
			return apierr.New(apierr.CodeIndexUnavailable, "index returned an unauthorized representative")
		}
		if requestContext.ProjectId != "" && representative.Scope != "global" && representative.ProjectId != requestContext.ProjectId && !strings.HasPrefix(representative.Scope, "org:") {
			return apierr.New(apierr.CodeIndexUnavailable, "index returned a representative outside the requested project")
		}
		if requestContext.OrgId != "" && strings.HasPrefix(representative.Scope, "org:") && representative.Scope != "org:"+requestContext.OrgId {
			return apierr.New(apierr.CodeIndexUnavailable, "index returned a representative outside the requested organization")
		}
		if snapshot.SearchInlineTextMaxChars == 0 && representative.TextTruncated {
			return apierr.New(apierr.CodeIndexUnavailable, "index truncated text without an explicit policy limit")
		}
	}
	return nil
}

func visibleByFilter(scope, projectID string, visibility *commonv1.VisibilityContext) bool {
	if visibility == nil {
		return true
	}
	if !visibility.IncludeGlobal && scope == "global" {
		return false
	}
	if len(visibility.Scopes) > 0 && !containsString(visibility.Scopes, scope) {
		return false
	}
	if len(visibility.ProjectIds) > 0 && scope != "global" && !strings.HasPrefix(scope, "org:") && !containsString(visibility.ProjectIds, projectID) {
		return false
	}
	if len(visibility.OrgIds) > 0 && strings.HasPrefix(scope, "org:") && !containsString(visibility.OrgIds, strings.TrimPrefix(scope, "org:")) {
		return false
	}
	return true
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func citationFor(representative *indexv1.Representative) *commonv1.CitationEnvelope {
	contentHash := representative.TextSha256
	if contentHash == "" {
		contentHash = sha256Hex(representative.Text)
	}
	quoteHash := sha256Hex(representative.Text)
	identityPayload := strings.Join([]string{
		representative.TenantId,
		representative.ProjectId,
		representative.EntryId,
		representative.ChunkId,
		representative.EvidenceId,
		representative.SourceRef,
		strconv.FormatInt(representative.Version, 10),
		contentHash,
	}, "\x00")
	return &commonv1.CitationEnvelope{
		CitationId:  "cite_" + sha256Hex(identityPayload)[:24],
		TenantId:    representative.TenantId,
		ProjectId:   representative.ProjectId,
		EntryId:     representative.EntryId,
		ChunkId:     representative.ChunkId,
		EvidenceId:  representative.EvidenceId,
		SourceRef:   representative.SourceRef,
		Version:     representative.Version,
		ContentHash: contentHash,
		QuoteHash:   quoteHash,
	}
}

func mapIndexError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return apierr.New(apierr.CodeRequestTimeout, "index request timed out")
	}
	if grpcStatus, ok := status.FromError(err); ok {
		err = transport.FromGRPCStatus(grpcStatus)
	}
	var known *apierr.Error
	if errors.As(err, &known) {
		switch known.Code {
		case apierr.CodeInternal, apierr.CodeWorkerUnavailable:
			return apierr.New(apierr.CodeIndexUnavailable, "index unavailable")
		default:
			return known
		}
	}
	return apierr.New(apierr.CodeIndexUnavailable, "index unavailable")
}

func mapEmbeddingError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return apierr.New(apierr.CodeEmbeddingTimeout, "embedding request timed out")
	}
	var known *apierr.Error
	if errors.As(err, &known) {
		switch known.Code {
		case apierr.CodeInternal:
			return apierr.New(apierr.CodeEmbeddingUnavailable, "embedding unavailable")
		default:
			return known
		}
	}
	return apierr.New(apierr.CodeEmbeddingUnavailable, "embedding unavailable")
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func parseSourceRef(value string) (string, string, int, bool) {
	if !sourceRefPattern.MatchString(value) {
		return "", "", 0, false
	}
	hash := strings.IndexByte(value, '#')
	tilde := strings.LastIndexByte(value, '~')
	if hash <= 0 || tilde <= hash {
		return "", "", 0, false
	}
	block, err := strconv.Atoi(value[tilde+1:])
	if err != nil || block < 0 {
		return "", "", 0, false
	}
	return value[:hash], value[hash+1 : tilde], block, true
}
