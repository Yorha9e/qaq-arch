package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

type migrationModeResponse struct {
	SchemaVersion string `json:"schema_version"`
	OK            bool   `json:"ok"`
	ConfigPath    string `json:"config_path"`
	TenantID      string `json:"tenant_id"`
	ProjectID     string `json:"project_id,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Mode          string `json:"mode"`
	Action        string `json:"action"`
}

type migrationContractPlanResponse struct {
	SchemaVersion    string   `json:"schema_version"`
	OK               bool     `json:"ok"`
	TenantID         string   `json:"tenant_id"`
	ProjectID        string   `json:"project_id,omitempty"`
	Scope            string   `json:"scope,omitempty"`
	Mode             string   `json:"mode"`
	RequiresApproval bool     `json:"requires_approval"`
	Steps            []string `json:"steps"`
}

func runMigrationModeSwitch(configPath string, args []string) (migrationModeResponse, error) {
	return runMigrationModeUpdate(configPath, "switch", args)
}

func runMigrationModeRollback(configPath string, args []string) (migrationModeResponse, error) {
	return runMigrationModeUpdate(configPath, "rollback", args)
}

func runMigrationModeUpdate(configPath, action string, args []string) (migrationModeResponse, error) {
	flags := newFlagSet("migration " + action)
	tenantID := flags.String("tenant", "", "tenant ID")
	projectID := flags.String("project", "", "optional project ID")
	scope := flags.String("scope", "", "optional scope")
	modeText := flags.String("mode", "", "legacy, dual, or new")
	actor := flags.String("actor", strings.TrimSpace(os.Getenv("QAQ_ACTOR")), "actor identity (defaults to QAQ_ACTOR)")
	if err := flags.Parse(args); err != nil {
		return migrationModeResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return migrationModeResponse{}, badRequest("%v", err)
	}
	if *tenantID == "" || *modeText == "" {
		return migrationModeResponse{}, badRequest("--tenant and --mode are required")
	}
	*actor = strings.TrimSpace(*actor)
	if *actor == "" {
		return migrationModeResponse{}, badRequest("--actor is required (or set QAQ_ACTOR)")
	}
	if *projectID != "" && *scope != "" {
		return migrationModeResponse{}, badRequest("--project and --scope cannot be combined")
	}
	mode := migrationflag.Mode(*modeText)
	change := migrationConfigChange{
		configPath: configPath,
		action:     action,
		actor:      *actor,
		tenantID:   *tenantID,
		projectID:  *projectID,
		scope:      *scope,
		mode:       string(mode),
	}
	if err := change.run(func() error {
		return migrationflag.UpdateFileValidated(configPath, *tenantID, *projectID, *scope, mode, func(path string) error {
			deployment, err := config.Load(path)
			if err != nil {
				return err
			}
			effective := deployment.Migration.Resolve(*tenantID, *projectID, *scope)
			if effective != mode {
				return badRequest("effective migration mode is %s after applying %s; a more specific override blocks this switch", effective, mode)
			}
			if *scope != "" {
				baseMode := deployment.Migration.Resolve(*tenantID, *projectID, "")
				if migrationModeRank(mode) < migrationModeRank(baseMode) {
					return badRequest("scope mode %s would downgrade the effective %s mode", mode, baseMode)
				}
			} else {
				for key, override := range deployment.Migration.ScopeModes {
					if !strings.HasPrefix(key, *tenantID+":") || override == mode {
						continue
					}
					relevant := *projectID == "" || key == *tenantID+":global" ||
						key == *tenantID+":project:"+*projectID || strings.HasPrefix(key, *tenantID+":org:")
					if relevant {
						return badRequest("scope override %s=%s blocks tenant/project switch to %s", key, override, mode)
					}
				}
			}
			return nil
		})
	}); err != nil {
		return migrationModeResponse{}, err
	}
	return migrationModeResponse{
		SchemaVersion: schemaVersion,
		OK:            true,
		ConfigPath:    configPath,
		TenantID:      *tenantID,
		ProjectID:     *projectID,
		Scope:         *scope,
		Mode:          string(mode),
		Action:        action,
	}, nil
}

func runMigrationModeClear(configPath string, args []string) (migrationModeResponse, error) {
	flags := newFlagSet("migration clear")
	tenantID := flags.String("tenant", "", "tenant ID")
	projectID := flags.String("project", "", "optional project ID")
	scope := flags.String("scope", "", "optional scope")
	actor := flags.String("actor", strings.TrimSpace(os.Getenv("QAQ_ACTOR")), "actor identity (defaults to QAQ_ACTOR)")
	if err := flags.Parse(args); err != nil {
		return migrationModeResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return migrationModeResponse{}, badRequest("%v", err)
	}
	if *tenantID == "" {
		return migrationModeResponse{}, badRequest("--tenant is required")
	}
	*actor = strings.TrimSpace(*actor)
	if *actor == "" {
		return migrationModeResponse{}, badRequest("--actor is required (or set QAQ_ACTOR)")
	}
	if *projectID != "" && *scope != "" {
		return migrationModeResponse{}, badRequest("--project and --scope cannot be combined")
	}
	change := migrationConfigChange{
		configPath: configPath,
		action:     "clear",
		actor:      *actor,
		tenantID:   *tenantID,
		projectID:  *projectID,
		scope:      *scope,
	}
	if err := change.run(func() error {
		if err := migrationflag.ClearFile(configPath, *tenantID, *projectID, *scope); err != nil {
			return err
		}
		_, err := config.Load(configPath)
		return err
	}); err != nil {
		return migrationModeResponse{}, err
	}
	return migrationModeResponse{
		SchemaVersion: schemaVersion,
		OK:            true,
		ConfigPath:    configPath,
		TenantID:      *tenantID,
		ProjectID:     *projectID,
		Scope:         *scope,
		Action:        "clear",
	}, nil
}

type migrationConfigChange struct {
	configPath string
	action     string
	actor      string
	tenantID   string
	projectID  string
	scope      string
	mode       string
}

func (c migrationConfigChange) run(apply func() error) error {
	deployment, err := config.Load(c.configPath)
	if err != nil {
		return err
	}
	database, err := openMigrationConfigAuditDatabase(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
	if err != nil {
		return err
	}
	defer func() { _ = database.Close() }()

	details := map[string]any{
		"action":        c.action,
		"config_path":   c.configPath,
		"storage_path":  deployment.Storage.Path,
		"tenant_id":     c.tenantID,
		"project_id":    c.projectID,
		"scope":         c.scope,
		"previous_mode": string(deployment.Migration.Resolve(c.tenantID, c.projectID, c.scope)),
	}
	if c.mode != "" {
		details["mode"] = c.mode
	}
	if err := appendMigrationConfigAudit(database, c.actor, "config.migration_change_requested", details); err != nil {
		return fmt.Errorf("record migration config change request: %w", err)
	}
	if err := apply(); err != nil {
		if auditErr := appendMigrationConfigAudit(database, c.actor, "config.migration_change_failed", migrationConfigFailureDetails(details, "config_update", err)); auditErr != nil {
			return errors.Join(err, auditErr)
		}
		return err
	}
	if err := appendMigrationConfigAudit(database, c.actor, "config.migration_change_applied", details); err != nil {
		if auditErr := appendMigrationConfigAudit(database, c.actor, "config.migration_change_failed", migrationConfigFailureDetails(details, "applied_audit", err)); auditErr != nil {
			return errors.Join(err, auditErr)
		}
		return err
	}
	return nil
}

func openMigrationConfigAuditDatabase(path string, busyTimeoutMS int) (*store.DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("migration audit database does not exist: %s", path)
		}
		return nil, fmt.Errorf("inspect migration audit database %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("migration audit database is not a regular file: %s", path)
	}

	readOnly, err := store.OpenRO(path, busyTimeoutMS)
	if err != nil {
		return nil, fmt.Errorf("open migration audit database read-only: %w", err)
	}
	defer func() { _ = readOnly.Close() }()
	var eventsTables int
	if err := readOnly.RO().GetContext(context.Background(), &eventsTables, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='events'`); err != nil {
		return nil, fmt.Errorf("inspect migration audit database tables: %w", err)
	}
	if eventsTables == 0 {
		return nil, fmt.Errorf("migration audit database has no events table: %s", path)
	}

	database, err := store.OpenRW(path, busyTimeoutMS)
	if err != nil {
		return nil, fmt.Errorf("open migration audit database: %w", err)
	}
	return database, nil
}

func migrationConfigFailureDetails(details map[string]any, phase string, cause error) map[string]any {
	failure := make(map[string]any, len(details)+2)
	for key, value := range details {
		failure[key] = value
	}
	failure["phase"] = phase
	failure["error"] = cause.Error()
	return failure
}

func appendMigrationConfigAudit(database *store.DB, actor, event string, details map[string]any) error {
	ctx := context.Background()
	tx, err := database.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.AppendOpsEventTx(ctx, tx, event, actor, "", details); err != nil {
		return err
	}
	return tx.Commit()
}

func runMigrationContractPlan(configPath string, args []string) (migrationContractPlanResponse, error) {
	flags := newFlagSet("migration contract-plan")
	tenantID := flags.String("tenant", "", "tenant ID")
	projectID := flags.String("project", "", "optional project ID")
	scope := flags.String("scope", "", "optional scope")
	if err := flags.Parse(args); err != nil {
		return migrationContractPlanResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return migrationContractPlanResponse{}, badRequest("%v", err)
	}
	if *tenantID == "" {
		return migrationContractPlanResponse{}, badRequest("--tenant is required")
	}
	deployment, err := config.Load(configPath)
	if err != nil {
		return migrationContractPlanResponse{}, err
	}
	mode := deployment.Migration.Resolve(*tenantID, *projectID, *scope)
	if mode != migrationflag.ModeNew {
		return migrationContractPlanResponse{}, badRequest("contract-plan requires migration mode new, got %s", mode)
	}
	return migrationContractPlanResponse{
		SchemaVersion:    schemaVersion,
		OK:               true,
		TenantID:         *tenantID,
		ProjectID:        *projectID,
		Scope:            *scope,
		Mode:             string(mode),
		RequiresApproval: true,
		Steps: []string{
			"verify migration_state and dual-read report are clean",
			"confirm rollback window and read-only legacy path",
			"remove legacy sync routes only after separate approval",
			"run full gates and rollback drill",
		},
	}, nil
}

func migrationModeRank(mode migrationflag.Mode) int {
	switch mode {
	case migrationflag.ModeLegacy:
		return 0
	case migrationflag.ModeDual:
		return 1
	case migrationflag.ModeNew:
		return 2
	default:
		return -1
	}
}

func migrationModeUsage() string {
	return fmt.Sprintf("usage: qaqctl migration switch|rollback|clear --tenant ID --actor ACTOR [--project ID] [--scope SCOPE] [--mode legacy|dual|new]")
}
