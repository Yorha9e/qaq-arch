package index

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/anchor"
)

var (
	ErrNotFound           = errors.New("index: not_found")
	ErrAmbiguousSourceRef = errors.New("index: ambiguous_source_ref")
)

// FetchEvidence 按 evidence_id、fetch_handle、entry_id+version 或 SourceRef 回查完整证据。
// resolve_quote presence 启用锚点重定位；普通 fetch 保持精确选择与 409 歧义语义。
func (b *MemoryBackend) FetchEvidence(ctx context.Context, req *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("index: fetch evidence request is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, err := b.activeForContext(req.GetContext())
	if err != nil {
		return nil, err
	}
	if req.ResolveQuote != nil {
		return fetchResolveEvidence(ctx, snapshot, req)
	}
	item, err := findEvidence(snapshot, req)
	if err != nil {
		return nil, err
	}
	if !authorizedItem(item, req.Context, req.Visibility) {
		return nil, ErrNotFound
	}
	return fetchEvidenceResponse(snapshot, req, item, item.AnchorState), nil
}

func fetchResolveEvidence(ctx context.Context, snapshot *Snapshot, req *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.SourceRef != nil {
		ref, err := anchor.Parse(*req.SourceRef)
		if err != nil {
			return nil, ErrNotFound
		}
		candidates := make([]anchor.Entry, 0)
		itemByEntryID := make(map[string]Item)
		for _, item := range snapshot.Items {
			if item.Path != ref.Path || !authorizedItem(item, req.Context, req.Visibility) {
				continue
			}
			candidates = append(candidates, anchorEntryFromItem(item))
			itemByEntryID[item.EntryID] = item
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].Version != candidates[j].Version {
				return candidates[i].Version < candidates[j].Version
			}
			if candidates[i].BlockIdx != candidates[j].BlockIdx {
				return candidates[i].BlockIdx < candidates[j].BlockIdx
			}
			return candidates[i].ID < candidates[j].ID
		})
		result := anchor.Resolve(candidates, ref, *req.ResolveQuote)
		if result.Entry == nil {
			return nil, ErrNotFound
		}
		item, ok := itemByEntryID[result.Entry.ID]
		if !ok {
			return nil, ErrNotFound
		}
		return fetchEvidenceResponse(snapshot, req, item, result.State), nil
	}

	if req.EvidenceId != nil || req.EntryId != nil || req.FetchHandle != nil {
		item, err := findEvidence(snapshot, req)
		if err != nil {
			return nil, err
		}
		if !authorizedItem(item, req.Context, req.Visibility) {
			return nil, ErrNotFound
		}
		state := item.AnchorState
		if state == "" || state == anchor.StateUnknown {
			state = anchor.StateResolved
		}
		if !anchor.QuoteMatches(anchorEntryFromItem(item), *req.ResolveQuote) {
			state = anchor.StateDrifted
		}
		return fetchEvidenceResponse(snapshot, req, item, state), nil
	}
	return nil, fmt.Errorf("index: evidence selector is required")
}

func anchorEntryFromItem(item Item) anchor.Entry {
	blockIdx := item.BlockIdx
	if blockIdx == 0 {
		if ref, err := anchor.Parse(item.SourceRef); err == nil {
			blockIdx = ref.BlockIdx
		}
	}
	return anchor.Entry{
		ID: item.EntryID, Path: item.Path, Section: item.Section, BlockIdx: blockIdx,
		Text: item.Text, QuotePrefix: item.QuotePrefix, QuoteSuffix: item.QuoteSuffix,
		Status: item.Status, Version: item.Version,
	}
}

func fetchEvidenceResponse(snapshot *Snapshot, req *indexv1.FetchEvidenceRequest, item Item, anchorState string) *indexv1.FetchEvidenceResponse {
	text, truncated := truncateText(item.Text, int(req.GetFetchEvidenceTextMaxChars()))
	rep := &indexv1.Representative{
		ChunkId:                item.ChunkID,
		EntryId:                item.EntryID,
		EvidenceId:             evidenceID(item),
		Text:                   text,
		TextTruncated:          truncated,
		TextSha256:             sha256Hex(item.Text),
		Qualified:              true,
		Status:                 item.Status,
		Version:                item.Version,
		Date:                   item.Date,
		SourceType:             item.SourceType,
		Scope:                  item.Scope,
		ProjectId:              item.ProjectID,
		TenantId:               item.TenantID,
		SourceRef:              item.SourceRef,
		CanonicalId:            item.CanonicalID,
		Alias:                  itemIsAlias(item),
		Conflict:               item.Conflict,
		ConflictWith:           append([]string(nil), item.ConflictWith...),
		AnchorState:            anchorState,
		DocumentId:             item.DocumentID,
		CurrentDocumentVersion: item.CurrentDocumentVersion,
		SupersedesId:           item.SupersedesID,
	}
	if truncated {
		rep.FetchHandle = makeFetchHandle(snapshot.Manifest.TenantID, snapshot.Manifest.IndexVersion, item.ChunkID)
	}
	return &indexv1.FetchEvidenceResponse{
		Context:       req.Context,
		Evidence:      rep,
		Citation:      citationFor(item),
		IndexVersion:  snapshot.Manifest.IndexVersion,
		PolicyVersion: req.Context.PolicyVersion,
		SchemaVersion: responseSchemaVersion(req.SchemaVersion),
	}
}

func findEvidence(snapshot *Snapshot, req *indexv1.FetchEvidenceRequest) (Item, error) {
	if req.EvidenceId != nil {
		for _, item := range snapshot.Items {
			if evidenceID(item) == *req.EvidenceId {
				return item, nil
			}
		}
		return Item{}, ErrNotFound
	}
	if req.FetchHandle != nil {
		tenant, version, chunkID, err := parseFetchHandle(*req.FetchHandle)
		if err != nil || tenant != snapshot.Manifest.TenantID || version != snapshot.Manifest.IndexVersion {
			return Item{}, ErrNotFound
		}
		for _, item := range snapshot.Items {
			if item.ChunkID == chunkID {
				return item, nil
			}
		}
		return Item{}, ErrNotFound
	}
	if req.EntryId != nil {
		if req.Version == nil {
			return Item{}, fmt.Errorf("index: version is required with entry_id")
		}
		for _, item := range snapshot.Items {
			if item.EntryID == *req.EntryId && item.Version == *req.Version {
				return item, nil
			}
		}
		return Item{}, ErrNotFound
	}
	if req.SourceRef != nil {
		var matches []Item
		for _, item := range snapshot.Items {
			if item.SourceRef == *req.SourceRef && authorizedItem(item, req.Context, req.Visibility) {
				matches = append(matches, item)
			}
		}
		if len(matches) == 0 {
			return Item{}, ErrNotFound
		}
		if len(matches) > 1 {
			return Item{}, ErrAmbiguousSourceRef
		}
		return matches[0], nil
	}
	return Item{}, fmt.Errorf("index: evidence selector is required")
}

// FetchDocument 按 doc_id 或 path+version 返回规范化文档分页。
func (b *MemoryBackend) FetchDocument(ctx context.Context, req *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, err := b.activeForContext(req.GetContext())
	if err != nil {
		return nil, err
	}
	doc, err := findDocument(snapshot, req)
	if err != nil {
		return nil, err
	}
	if doc.TenantID != req.Context.TenantId {
		return nil, ErrNotFound
	}
	if doc.ProjectID != "" && (req.Context.ProjectId == "" || doc.ProjectID != req.Context.ProjectId) {
		return nil, ErrNotFound
	}
	if strings.HasPrefix(doc.Scope, "org:") && (req.Context.OrgId == "" || doc.Scope != "org:"+req.Context.OrgId) {
		return nil, ErrNotFound
	}
	offset := 0
	if req.PageToken != "" {
		offset, err = parsePageToken(req.PageToken, snapshot.Manifest.TenantID, doc.DocID, doc.Version)
		if err != nil {
			return nil, err
		}
	}
	runes := []rune(doc.Text)
	if offset < 0 {
		return nil, fmt.Errorf("index: invalid page token offset")
	}
	if offset > len(runes) {
		offset = len(runes)
	}
	const defaultPageSize = 20
	pageSize := int(req.GetFetchDocumentPageSize())
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	effectivePageSize := pageSize
	if maxChars := int(req.GetFetchDocumentTextMaxChars()); maxChars > 0 && maxChars < effectivePageSize {
		effectivePageSize = maxChars
	}
	requestedEnd := offset + pageSize
	if requestedEnd > len(runes) {
		requestedEnd = len(runes)
	}
	fullPage := string(runes[offset:requestedEnd])
	end := offset + effectivePageSize
	if end > requestedEnd {
		end = requestedEnd
	}
	page := string(runes[offset:end])
	response := &indexv1.FetchDocumentResponse{
		Context:       req.Context,
		DocId:         doc.DocID,
		Path:          doc.Path,
		Version:       int64Pointer(doc.Version),
		Text:          page,
		TextTruncated: end < len(runes),
		TextSha256:    sha256Hex(fullPage),
		PageSize:      int32(effectivePageSize),
		TotalChars:    int64(len(runes)),
		IndexVersion:  snapshot.Manifest.IndexVersion,
		PolicyVersion: req.Context.PolicyVersion,
		SchemaVersion: responseSchemaVersion(req.SchemaVersion),
		ProjectId:     doc.ProjectID,
		Scope:         doc.Scope,
	}
	if end < len(runes) {
		response.NextPageToken = makePageToken(snapshot.Manifest.TenantID, doc.DocID, doc.Version, end)
	}
	return response, nil
}

func findDocument(snapshot *Snapshot, req *indexv1.FetchDocumentRequest) (Document, error) {
	var matches []Document
	switch selector := req.Document.(type) {
	case *indexv1.FetchDocumentRequest_DocId:
		for _, doc := range snapshot.Documents {
			if doc.DocID == selector.DocId && (req.Version == nil || doc.Version == *req.Version) && authorizedDocument(doc, req.Context) {
				matches = append(matches, doc)
			}
		}
	case *indexv1.FetchDocumentRequest_Path:
		if req.Version == nil {
			return Document{}, fmt.Errorf("index: version is required with path")
		}
		for _, doc := range snapshot.Documents {
			if doc.Path == selector.Path && doc.Version == *req.Version && authorizedDocument(doc, req.Context) {
				matches = append(matches, doc)
			}
		}
	default:
		return Document{}, fmt.Errorf("index: document selector is required")
	}
	if len(matches) == 0 {
		return Document{}, ErrNotFound
	}
	if len(matches) > 1 {
		return Document{}, ErrAmbiguousSourceRef
	}
	return matches[0], nil
}

func authorizedDocument(doc Document, ctx *commonv1.RequestContext) bool {
	if ctx == nil || doc.TenantID != ctx.TenantId {
		return false
	}
	if doc.ProjectID != "" && (ctx.ProjectId == "" || doc.ProjectID != ctx.ProjectId) {
		return false
	}
	if strings.HasPrefix(doc.Scope, "org:") && (ctx.OrgId == "" || doc.Scope != "org:"+ctx.OrgId) {
		return false
	}
	return true
}

func citationFor(item Item) *commonv1.CitationEnvelope {
	contentHash := sha256Hex(item.Text)
	quoteHash := contentHash
	idPayload := strings.Join([]string{item.TenantID, item.ProjectID, item.EntryID, item.ChunkID, evidenceID(item), item.SourceRef, strconv.FormatInt(item.Version, 10), contentHash}, "\x00")
	return &commonv1.CitationEnvelope{
		CitationId:  "cite_" + sha256Hex(idPayload)[:24],
		TenantId:    item.TenantID,
		ProjectId:   item.ProjectID,
		EntryId:     item.EntryID,
		ChunkId:     item.ChunkID,
		EvidenceId:  evidenceID(item),
		SourceRef:   item.SourceRef,
		Version:     item.Version,
		ContentHash: contentHash,
		QuoteHash:   quoteHash,
	}
}

func makeFetchHandle(tenantID, indexVersion, chunkID string) string {
	raw := strings.Join([]string{tenantID, indexVersion, chunkID}, "\x00")
	return "fh_" + base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func parseFetchHandle(handle string) (string, string, string, error) {
	if !strings.HasPrefix(handle, "fh_") {
		return "", "", "", fmt.Errorf("index: invalid fetch handle")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(handle, "fh_"))
	if err != nil {
		return "", "", "", fmt.Errorf("index: invalid fetch handle")
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", fmt.Errorf("index: invalid fetch handle")
	}
	return parts[0], parts[1], parts[2], nil
}

func makePageToken(tenantID, docID string, version int64, offset int) string {
	raw := strings.Join([]string{tenantID, docID, strconv.FormatInt(version, 10), strconv.Itoa(offset)}, "\x00")
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func parsePageToken(token, tenantID, docID string, version int64) (int, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, fmt.Errorf("index: invalid page token")
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 4 || parts[0] != tenantID || parts[1] != docID || parts[2] != strconv.FormatInt(version, 10) {
		return 0, fmt.Errorf("index: invalid page token")
	}
	offset, err := strconv.Atoi(parts[3])
	if err != nil {
		return 0, fmt.Errorf("index: invalid page token")
	}
	return offset, nil
}

func int64Pointer(v int64) *int64 { return &v }
