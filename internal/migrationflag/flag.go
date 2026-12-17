// Package migrationflag resolves per-tenant migration rollout modes.
package migrationflag

import (
	"fmt"
	"strings"
)

// Mode selects the compatibility behavior for a tenant/project/scope.
type Mode string

const (
	ModeLegacy Mode = "legacy"
	ModeDual   Mode = "dual"
	ModeNew    Mode = "new"
)

// Config is the migration rollout configuration. Project keys are tenant/project;
// scope keys are tenant:scope.
type Config struct {
	DefaultMode  Mode
	TenantModes  map[string]Mode
	ProjectModes map[string]Mode
	ScopeModes   map[string]Mode
}

// Validate fails closed on unknown modes or empty override keys.
func (c *Config) Validate() error {
	if c.DefaultMode == "" {
		c.DefaultMode = ModeLegacy
	}
	if err := validateMode(c.DefaultMode); err != nil {
		return err
	}
	for key, mode := range c.TenantModes {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("migration: tenant mode key is empty")
		}
		if err := validateMode(mode); err != nil {
			return fmt.Errorf("migration: tenant %s: %w", key, err)
		}
	}
	for key, mode := range c.ProjectModes {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("migration: project mode key is empty")
		}
		if err := validateMode(mode); err != nil {
			return fmt.Errorf("migration: project %s: %w", key, err)
		}
	}
	for key, mode := range c.ScopeModes {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("migration: scope mode key is empty")
		}
		if err := validateMode(mode); err != nil {
			return fmt.Errorf("migration: scope %s: %w", key, err)
		}
	}
	return nil
}

// Resolve applies default -> tenant -> project -> scope overrides.
func (c Config) Resolve(tenantID, projectID, scope string) Mode {
	mode := c.DefaultMode
	if mode == "" {
		mode = ModeLegacy
	}
	if override, ok := c.TenantModes[tenantID]; ok {
		mode = override
	}
	if projectID != "" {
		if override, ok := c.ProjectModes[tenantID+"/"+projectID]; ok {
			mode = override
		}
	}
	if scope != "" {
		if override, ok := c.ScopeModes[tenantID+":"+scope]; ok {
			mode = override
		}
	}
	return mode
}

// LegacySyncAllowed reports whether the compatibility routes remain enabled.
func (c Config) LegacySyncAllowed(tenantID, projectID, scope string) bool {
	return c.Resolve(tenantID, projectID, scope) != ModeNew
}

func validateMode(mode Mode) error {
	switch mode {
	case ModeLegacy, ModeDual, ModeNew:
		return nil
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
}
