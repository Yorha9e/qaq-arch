package kprofile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
)

// ErrUnknownProfile identifies a profile selection that is not present in the
// provider's validated file set.
var ErrUnknownProfile = errors.New("kprofile: unknown profile_id")

// Provider resolves immutable knowledge-profile snapshots and supports atomic
// reload of the complete validated file set.
type Provider interface {
	Load(ctx context.Context, tenantID, projectID, profileID string) (*Snapshot, error)
	Reload(ctx context.Context) error
}

// ProfileLister is an optional operational view of the provider's active base
// profiles. It does not apply tenant or project overlays.
type ProfileLister interface {
	List(context.Context) ([]Snapshot, error)
}

// FileConfig configures profile discovery and default -> tenant -> project
// overlays. Map keys are tenant IDs or tenant/project keys respectively.
type FileConfig struct {
	Dir             string
	DefaultProfile  string
	TenantProfiles  map[string]string
	ProjectProfiles map[string]string
}

// FileProvider implements Provider from a directory of strict TOML profiles.
type FileProvider struct {
	config  FileConfig
	current atomic.Pointer[providerState]
}

// FileProfileProvider is the ADR-qualified alias for FileProvider.
type FileProfileProvider = FileProvider

type providerState struct {
	byName map[string]*profileDocument
	byID   map[string]*profileDocument
}

var _ Provider = (*FileProvider)(nil)

// NewFileProvider validates every profile and all references before publishing
// the initial state.
func NewFileProvider(config FileConfig) (*FileProvider, error) {
	if strings.TrimSpace(config.Dir) == "" {
		return nil, fmt.Errorf("kprofile: profile directory is required")
	}
	if strings.TrimSpace(config.DefaultProfile) == "" {
		return nil, fmt.Errorf("kprofile: default profile is required")
	}
	config.TenantProfiles = cloneStringMap(config.TenantProfiles)
	config.ProjectProfiles = cloneStringMap(config.ProjectProfiles)
	provider := &FileProvider{config: config}
	state, err := loadProviderState(context.Background(), config)
	if err != nil {
		return nil, err
	}
	provider.current.Store(state)
	return provider, nil
}

// NewFileProfileProvider is an alias constructor for NewFileProvider.
func NewFileProfileProvider(config FileConfig) (*FileProvider, error) {
	return NewFileProvider(config)
}

// NewProvider is a concise alias constructor for NewFileProvider.
func NewProvider(config FileConfig) (*FileProvider, error) {
	return NewFileProvider(config)
}

// Load resolves the selected base profile and then applies tenant and project
// overlays. Each present table or array is replaced as one group.
func (p *FileProvider) Load(ctx context.Context, tenantID, projectID, profileID string) (*Snapshot, error) {
	if p == nil {
		return nil, fmt.Errorf("kprofile: nil provider")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if tenantID == "" {
		return nil, fmt.Errorf("kprofile: tenant_id is required")
	}
	state := p.current.Load()
	if state == nil {
		return nil, fmt.Errorf("kprofile: provider has no profile state")
	}

	selected := profileID
	if selected == "" {
		selected = p.config.DefaultProfile
	}
	base := lookupDocument(state, selected)
	if base == nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownProfile, selected)
	}

	resolved := cloneSnapshot(&base.profile)
	resolved.TenantID = tenantID
	resolved.ProjectID = projectID
	present := clonePresence(base.present)

	if tenantName, ok := p.config.TenantProfiles[tenantID]; ok {
		document := lookupDocument(state, tenantName)
		if document == nil {
			return nil, fmt.Errorf("kprofile: tenant %q references unknown profile %q", tenantID, tenantName)
		}
		applyOverlay(resolved, present, document)
	}
	if projectID != "" {
		key := tenantID + "/" + projectID
		if projectName, ok := p.config.ProjectProfiles[key]; ok {
			document := lookupDocument(state, projectName)
			if document == nil {
				return nil, fmt.Errorf("kprofile: project %q references unknown profile %q", key, projectName)
			}
			applyOverlay(resolved, present, document)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSnapshot(resolved, present); err != nil {
		return nil, fmt.Errorf("kprofile: invalid compiled profile: %w", err)
	}
	hash, err := ConfigHash(resolved)
	if err != nil {
		return nil, err
	}
	resolved.ConfigHash = hash
	return resolved, nil
}

// Reload validates a complete new state before atomically replacing the old
// one. Any read, parse, validation, or reference error leaves the old state
// active.
func (p *FileProvider) Reload(ctx context.Context) error {
	if p == nil {
		return fmt.Errorf("kprofile: nil provider")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state, err := loadProviderState(ctx, p.config)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.current.Store(state)
	return nil
}

// List returns immutable copies of the active base profiles in stable ID order.
func (p *FileProvider) List(ctx context.Context) ([]Snapshot, error) {
	if p == nil {
		return nil, fmt.Errorf("kprofile: nil provider")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := p.current.Load()
	if state == nil {
		return nil, fmt.Errorf("kprofile: provider has no profile state")
	}
	profiles := make([]Snapshot, 0, len(state.byID))
	for _, document := range state.byID {
		profiles = append(profiles, *cloneSnapshot(&document.profile))
	}
	sort.Slice(profiles, func(i, j int) bool {
		if profiles[i].ProfileID != profiles[j].ProfileID {
			return profiles[i].ProfileID < profiles[j].ProfileID
		}
		return profiles[i].ProfileVersion < profiles[j].ProfileVersion
	})
	return profiles, nil
}

func loadProviderState(ctx context.Context, config FileConfig) (*providerState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(config.Dir)
	if err != nil {
		return nil, fmt.Errorf("kprofile: read profile directory: %w", err)
	}
	state := &providerState{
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
		document, err := compileFile(filepath.Join(config.Dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if _, exists := state.byName[document.name]; exists {
			return nil, fmt.Errorf("kprofile: duplicate profile name %q", document.name)
		}
		if _, exists := state.byID[document.profile.ProfileID]; exists {
			return nil, fmt.Errorf("kprofile: duplicate profile_id %q", document.profile.ProfileID)
		}
		state.byName[document.name] = document
		state.byID[document.profile.ProfileID] = document
	}
	if len(state.byName) == 0 {
		return nil, fmt.Errorf("kprofile: no TOML profiles found in %s", config.Dir)
	}
	if lookupDocument(state, config.DefaultProfile) == nil {
		return nil, fmt.Errorf("kprofile: default profile %q not found", config.DefaultProfile)
	}
	for tenantID, name := range config.TenantProfiles {
		if tenantID == "" || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("kprofile: tenant_profiles contains an empty key or value")
		}
		if lookupDocument(state, name) == nil {
			return nil, fmt.Errorf("kprofile: tenant %q references unknown profile %q", tenantID, name)
		}
	}
	for projectKey, name := range config.ProjectProfiles {
		if projectKey == "" || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("kprofile: project_profiles contains an empty key or value")
		}
		if lookupDocument(state, name) == nil {
			return nil, fmt.Errorf("kprofile: project %q references unknown profile %q", projectKey, name)
		}
	}
	return state, nil
}

func lookupDocument(state *providerState, name string) *profileDocument {
	name = strings.TrimSuffix(name, ".toml")
	if document := state.byName[name]; document != nil {
		return document
	}
	return state.byID[name]
}

func applyOverlay(profile *Snapshot, present map[string]bool, overlay *profileDocument) {
	profile.overlayApplied = true
	profile.ProfileVersion = overlay.profile.ProfileVersion
	if overlay.present["visibility"] {
		profile.VisibleFields = cloneStrings(overlay.profile.VisibleFields)
		profile.HiddenFields = cloneStrings(overlay.profile.HiddenFields)
		profile.ProtectedFields = cloneStrings(overlay.profile.ProtectedFields)
		present["visibility"] = true
	}
	if overlay.present["mapping"] {
		profile.FieldMappings = cloneStringMap(overlay.profile.FieldMappings)
		present["mapping"] = true
	}
	if overlay.present["status_mapping"] {
		profile.StatusMapping = cloneStringMap(overlay.profile.StatusMapping)
		present["status_mapping"] = true
	}
	if overlay.present["timeline"] {
		profile.Timeline = overlay.profile.Timeline
		profile.Timeline.EntityKey = cloneStrings(overlay.profile.Timeline.EntityKey)
		profile.Timeline.EventTypes = cloneStrings(overlay.profile.Timeline.EventTypes)
		if overlay.profile.Timeline.DistanceBands != nil {
			profile.Timeline.DistanceBands = make([]DistanceBand, len(overlay.profile.Timeline.DistanceBands))
			copy(profile.Timeline.DistanceBands, overlay.profile.Timeline.DistanceBands)
		}
		present["timeline"] = true
	}
	if overlay.present["liveness"] {
		profile.Liveness = overlay.profile.Liveness
		profile.Liveness.Priority = cloneStrings(overlay.profile.Liveness.Priority)
		profile.Liveness.Rules = cloneStringMap(overlay.profile.Liveness.Rules)
		present["liveness"] = true
	}
	if overlay.present["credit"] {
		profile.Credit = overlay.profile.Credit
		present["credit"] = true
	}
	if overlay.present["defaults"] {
		profile.Defaults = overlay.profile.Defaults
		present["defaults"] = true
	}
	if overlay.present["compatibility"] {
		profile.Compatibility = overlay.profile.Compatibility
		present["compatibility"] = true
	}
}

func clonePresence(values map[string]bool) map[string]bool {
	result := make(map[string]bool, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}
