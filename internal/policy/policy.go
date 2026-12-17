// Package policy loads and compiles versioned retrieval policy profiles.
package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/upload"
)

// RecallPolicy contains the compiled multi-channel recall knobs.
type RecallPolicy struct {
	Dense             bool    `json:"dense"`
	BM25              bool    `json:"bm25"`
	Entity            bool    `json:"entity"`
	Title             bool    `json:"title"`
	Time              bool    `json:"time"`
	PerChannelK       int     `json:"per_channel_k"`
	BM25K             int     `json:"bm25_k"`
	RRFK              int     `json:"rrf_k"`
	PoolCap           int     `json:"pool_cap"`
	BM25Theta         float64 `json:"bm25_theta"`
	BM25QualifiedRank int     `json:"bm25_qualified_rank"`
}

// Profile is a compiled policy profile.
type Profile struct {
	SchemaVersion             string       `json:"schema_version"`
	PolicyID                  string       `json:"policy_id"`
	SearchInlineTextMaxChars  int          `json:"search_inline_text_max_chars"`
	FetchEvidenceTextMaxChars int          `json:"fetch_evidence_text_max_chars"`
	FetchDocumentTextMaxChars int          `json:"fetch_document_text_max_chars"`
	FetchDocumentPageSize     int          `json:"fetch_document_page_size"`
	UploadMaxBytes            int64        `json:"upload_max_bytes"`
	UploadMaxTotalBytes       int64        `json:"upload_max_total_bytes"`
	UploadChunkSizeBytes      int64        `json:"upload_chunk_size_bytes"`
	FeedbackEnabled           bool         `json:"feedback_enabled"`
	FeedbackShadowEnabled     bool         `json:"feedback_shadow_enabled"`
	FeedbackMaxTargetRefs     int          `json:"feedback_max_target_refs"`
	Recall                    RecallPolicy `json:"recall_policy"`
	TopK                      int          `json:"top_k"`
	ContextBudget             int          `json:"context_budget"`
	MinSim                    float64      `json:"min_sim"`
}

// Snapshot is an immutable policy resolution for one tenant/project context.
type Snapshot struct {
	Profile
	TenantID      string `json:"tenant_id"`
	ProjectID     string `json:"project_id"`
	PolicyVersion string `json:"policy_version"`
	ConfigHash    string `json:"config_hash"`
}

// LoaderConfig configures profile discovery and tenant/project overlays.
type LoaderConfig struct {
	Dir             string
	DefaultProfile  string
	TenantProfiles  map[string]string
	ProjectProfiles map[string]string
}

// Loader owns an atomically replaceable set of validated profile documents.
type Loader struct {
	config  LoaderConfig
	current atomic.Pointer[loaderState]
}

type loaderState struct {
	byName map[string]*profileDocument
	byID   map[string]*profileDocument
}

type profileDocument struct {
	name          string
	policyID      string
	schemaVersion string
	version       string
	patch         map[string]any
}

// NewLoader validates all profiles before publishing the initial state.
func NewLoader(config LoaderConfig) (*Loader, error) {
	if strings.TrimSpace(config.Dir) == "" {
		return nil, fmt.Errorf("policy: profile directory is required")
	}
	if strings.TrimSpace(config.DefaultProfile) == "" {
		return nil, fmt.Errorf("policy: default profile is required")
	}
	config.TenantProfiles = maps.Clone(config.TenantProfiles)
	config.ProjectProfiles = maps.Clone(config.ProjectProfiles)
	loader := &Loader{config: config}
	state, err := loadState(context.Background(), config)
	if err != nil {
		return nil, err
	}
	loader.current.Store(state)
	return loader, nil
}

// Resolve compiles default -> tenant -> project for the requested policy ID.
func (l *Loader) Resolve(ctx context.Context, tenantID, projectID, policyID string) (*Snapshot, error) {
	if l == nil {
		return nil, fmt.Errorf("policy: nil loader")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if tenantID == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "tenant_id is required")
	}
	state := l.current.Load()
	if state == nil {
		return nil, fmt.Errorf("policy: loader has no profile state")
	}

	selected := policyID
	if selected == "" {
		selected = l.config.DefaultProfile
	}
	base := lookupProfile(state, selected)
	if base == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "unknown policy_id: "+selected)
	}

	profile := DefaultProfile()
	if err := applyDocument(&profile, base); err != nil {
		return nil, fmt.Errorf("policy: apply %s: %w", base.name, err)
	}
	profile.PolicyID = base.policyID
	version := base.version
	if version == "" {
		version = base.schemaVersion
	}

	chain := []*profileDocument{base}
	if tenantName, ok := l.config.TenantProfiles[tenantID]; ok {
		document := lookupProfile(state, tenantName)
		if document == nil {
			return nil, fmt.Errorf("policy: tenant %q references unknown profile %q", tenantID, tenantName)
		}
		if err := applyDocument(&profile, document); err != nil {
			return nil, fmt.Errorf("policy: apply tenant profile %s: %w", document.name, err)
		}
		if document.version != "" {
			version = document.version
		}
		chain = append(chain, document)
	}
	if projectID != "" {
		key := tenantID + "/" + projectID
		if projectName, ok := l.config.ProjectProfiles[key]; ok {
			document := lookupProfile(state, projectName)
			if document == nil {
				return nil, fmt.Errorf("policy: project %q references unknown profile %q", key, projectName)
			}
			if err := applyDocument(&profile, document); err != nil {
				return nil, fmt.Errorf("policy: apply project profile %s: %w", document.name, err)
			}
			if document.version != "" {
				version = document.version
			}
			chain = append(chain, document)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateProfile(profile); err != nil {
		return nil, fmt.Errorf("policy: invalid compiled profile: %w", err)
	}

	hash, err := configHash(profile)
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		Profile:       profile,
		TenantID:      tenantID,
		ProjectID:     projectID,
		PolicyVersion: version,
		ConfigHash:    hash,
	}, nil
}

// Reload validates a complete new state before atomically replacing the old one.
func (l *Loader) Reload(ctx context.Context) error {
	if l == nil {
		return fmt.Errorf("policy: nil loader")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state, err := loadState(ctx, l.config)
	if err != nil {
		return err
	}
	l.current.Store(state)
	return nil
}

// DefaultProfile returns the legacy-compatible compiled defaults.
func DefaultProfile() Profile {
	return Profile{
		SchemaVersion:             "1",
		PolicyID:                  "default",
		SearchInlineTextMaxChars:  0,
		FetchEvidenceTextMaxChars: 0,
		FetchDocumentTextMaxChars: 0,
		FetchDocumentPageSize:     20,
		UploadMaxBytes:            10 * 1024 * 1024,
		UploadMaxTotalBytes:       128 * 1024 * 1024,
		UploadChunkSizeBytes:      1024 * 1024,
		FeedbackEnabled:           true,
		FeedbackShadowEnabled:     false,
		FeedbackMaxTargetRefs:     20,
		Recall: RecallPolicy{
			Dense:             true,
			BM25:              true,
			Entity:            true,
			Title:             true,
			Time:              true,
			PerChannelK:       20,
			BM25K:             0,
			RRFK:              60,
			PoolCap:           40,
			BM25Theta:         0,
			BM25QualifiedRank: 5,
		},
		TopK:          20,
		ContextBudget: 6,
		MinSim:        0.55,
	}
}

// ToProto converts a snapshot to the common protobuf contract.
func (s *Snapshot) ToProto() *commonv1.PolicySnapshot {
	if s == nil {
		return nil
	}
	return &commonv1.PolicySnapshot{
		PolicyId:                  s.PolicyID,
		PolicyVersion:             s.PolicyVersion,
		ConfigHash:                s.ConfigHash,
		TenantId:                  s.TenantID,
		ProjectId:                 s.ProjectID,
		SchemaVersion:             s.SchemaVersion,
		SearchInlineTextMaxChars:  int32(s.SearchInlineTextMaxChars),
		FetchEvidenceTextMaxChars: int32(s.FetchEvidenceTextMaxChars),
		FetchDocumentTextMaxChars: int32(s.FetchDocumentTextMaxChars),
		FetchDocumentPageSize:     int32(s.FetchDocumentPageSize),
		UploadMaxBytes:            s.UploadMaxBytes,
		UploadMaxTotalBytes:       s.UploadMaxTotalBytes,
		UploadChunkSizeBytes:      s.UploadChunkSizeBytes,
		FeedbackEnabled:           s.FeedbackEnabled,
		FeedbackShadowEnabled:     s.FeedbackShadowEnabled,
		FeedbackMaxTargetRefs:     int32(s.FeedbackMaxTargetRefs),
		TopK:                      int32(s.TopK),
		ContextBudget:             int32(s.ContextBudget),
		MinSim:                    s.MinSim,
		RecallPolicy: &commonv1.RecallPolicy{
			Dense:             s.Recall.Dense,
			Bm25:              s.Recall.BM25,
			Entity:            s.Recall.Entity,
			Title:             s.Recall.Title,
			Time:              s.Recall.Time,
			PerChannelK:       int32(s.Recall.PerChannelK),
			Bm25K:             int32(s.Recall.BM25K),
			RrfK:              int32(s.Recall.RRFK),
			PoolCap:           int32(s.Recall.PoolCap),
			Bm25Theta:         s.Recall.BM25Theta,
			Bm25QualifiedRank: int32(s.Recall.BM25QualifiedRank),
		},
	}
}

func loadState(ctx context.Context, config LoaderConfig) (*loaderState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(config.Dir)
	if err != nil {
		return nil, fmt.Errorf("policy: read profile directory: %w", err)
	}
	state := &loaderState{
		byName: make(map[string]*profileDocument),
		byID:   make(map[string]*profileDocument),
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".toml" {
			continue
		}
		document, err := loadProfile(filepath.Join(config.Dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if _, exists := state.byName[document.name]; exists {
			return nil, fmt.Errorf("policy: duplicate profile name %q", document.name)
		}
		if _, exists := state.byID[document.policyID]; exists {
			return nil, fmt.Errorf("policy: duplicate policy_id %q", document.policyID)
		}
		state.byName[document.name] = document
		state.byID[document.policyID] = document
	}
	if len(state.byName) == 0 {
		return nil, fmt.Errorf("policy: no TOML profiles found in %s", config.Dir)
	}
	if lookupProfile(state, config.DefaultProfile) == nil {
		return nil, fmt.Errorf("policy: default profile %q not found", config.DefaultProfile)
	}
	for tenantID, name := range config.TenantProfiles {
		if lookupProfile(state, name) == nil {
			return nil, fmt.Errorf("policy: tenant %q references unknown profile %q", tenantID, name)
		}
	}
	for projectKey, name := range config.ProjectProfiles {
		if lookupProfile(state, name) == nil {
			return nil, fmt.Errorf("policy: project %q references unknown profile %q", projectKey, name)
		}
	}
	return state, nil
}

func lookupProfile(state *loaderState, name string) *profileDocument {
	name = strings.TrimSuffix(name, ".toml")
	if document := state.byName[name]; document != nil {
		return document
	}
	return state.byID[name]
}

func applyDocument(profile *Profile, document *profileDocument) error {
	if document.schemaVersion != profile.SchemaVersion {
		return fmt.Errorf("schema_version %q does not match %q", document.schemaVersion, profile.SchemaVersion)
	}
	for key, value := range document.patch {
		if err := applyValue(profile, key, value); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

func configHash(profile Profile) (string, error) {
	// encoding/json sorts string map keys, giving a stable canonical object
	// ordering while preserving int64 upload limits without float conversion.
	canonicalProfile := map[string]any{
		"schema_version":                profile.SchemaVersion,
		"policy_id":                     profile.PolicyID,
		"search_inline_text_max_chars":  profile.SearchInlineTextMaxChars,
		"fetch_evidence_text_max_chars": profile.FetchEvidenceTextMaxChars,
		"fetch_document_text_max_chars": profile.FetchDocumentTextMaxChars,
		"fetch_document_page_size":      profile.FetchDocumentPageSize,
		"upload_max_bytes":              profile.UploadMaxBytes,
		"upload_max_total_bytes":        profile.UploadMaxTotalBytes,
		"upload_chunk_size_bytes":       profile.UploadChunkSizeBytes,
		"feedback_enabled":              profile.FeedbackEnabled,
		"feedback_shadow_enabled":       profile.FeedbackShadowEnabled,
		"feedback_max_target_refs":      profile.FeedbackMaxTargetRefs,
		"top_k":                         profile.TopK,
		"context_budget":                profile.ContextBudget,
		"min_sim":                       profile.MinSim,
		"recall_policy": map[string]any{
			"dense":               profile.Recall.Dense,
			"bm25":                profile.Recall.BM25,
			"entity":              profile.Recall.Entity,
			"title":               profile.Recall.Title,
			"time":                profile.Recall.Time,
			"per_channel_k":       profile.Recall.PerChannelK,
			"bm25_k":              profile.Recall.BM25K,
			"rrf_k":               profile.Recall.RRFK,
			"pool_cap":            profile.Recall.PoolCap,
			"bm25_theta":          profile.Recall.BM25Theta,
			"bm25_qualified_rank": profile.Recall.BM25QualifiedRank,
		},
	}
	canonical, err := json.Marshal(canonicalProfile)
	if err != nil {
		return "", fmt.Errorf("policy: canonical JSON: %w", err)
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func validateProfile(profile Profile) error {
	if profile.SchemaVersion != "1" {
		return fmt.Errorf("unsupported schema_version %q", profile.SchemaVersion)
	}
	if !validPolicyID(profile.PolicyID) {
		return fmt.Errorf("invalid policy_id %q", profile.PolicyID)
	}
	if profile.SearchInlineTextMaxChars < 0 || profile.FetchEvidenceTextMaxChars < 0 || profile.FetchDocumentTextMaxChars < 0 {
		return fmt.Errorf("text limits must be non-negative")
	}
	if profile.FetchDocumentPageSize < 1 || profile.FetchDocumentPageSize > 1000 {
		return fmt.Errorf("fetch_document_page_size must be between 1 and 1000")
	}
	if profile.UploadMaxBytes <= 0 || profile.UploadMaxTotalBytes <= 0 || profile.UploadChunkSizeBytes <= 0 {
		return fmt.Errorf("upload limits must be positive")
	}
	if profile.UploadMaxBytes > upload.MaxFileBytes {
		return fmt.Errorf("upload_max_bytes %d exceeds transport limit %d", profile.UploadMaxBytes, upload.MaxFileBytes)
	}
	if profile.UploadMaxTotalBytes < profile.UploadMaxBytes {
		return fmt.Errorf("upload_max_total_bytes must be at least upload_max_bytes")
	}
	if profile.FeedbackMaxTargetRefs < 0 {
		return fmt.Errorf("feedback_max_target_refs must be non-negative")
	}
	if profile.TopK < 1 || profile.TopK > 100 {
		return fmt.Errorf("top_k must be between 1 and 100")
	}
	if profile.ContextBudget < 1 {
		return fmt.Errorf("context_budget must be positive")
	}
	if math.IsNaN(profile.MinSim) || math.IsInf(profile.MinSim, 0) || profile.MinSim < 0 || profile.MinSim > 1 {
		return fmt.Errorf("min_sim must be between 0 and 1")
	}
	if profile.Recall.PerChannelK < 1 || profile.Recall.BM25K < 0 || profile.Recall.RRFK < 1 || profile.Recall.PoolCap < 1 || profile.Recall.BM25QualifiedRank < 1 {
		return fmt.Errorf("recall rank limits are invalid")
	}
	if math.IsNaN(profile.Recall.BM25Theta) || math.IsInf(profile.Recall.BM25Theta, 0) || profile.Recall.BM25Theta < 0 || profile.Recall.BM25Theta > 1 {
		return fmt.Errorf("bm25_theta must be between 0 and 1")
	}
	return nil
}

func validPolicyID(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for index, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			continue
		}
		if index > 0 && (char == '-' || char == '_' || char == '.') {
			continue
		}
		return false
	}
	return true
}
