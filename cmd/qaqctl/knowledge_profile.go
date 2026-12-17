package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/toml"
)

type knowledgeProfileListItem struct {
	ProfileID      string `json:"profile_id"`
	ProfileVersion string `json:"profile_version"`
	ConfigHash     string `json:"config_hash"`
}

type knowledgeProfileListResponse struct {
	SchemaVersion string                     `json:"schema_version"`
	Profiles      []knowledgeProfileListItem `json:"profiles"`
}

type knowledgeProfileValidationError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

type knowledgeProfileValidateResponse struct {
	SchemaVersion string                            `json:"schema_version"`
	Valid         bool                              `json:"valid"`
	Errors        []knowledgeProfileValidationError `json:"errors"`
	ConfigHash    *string                           `json:"config_hash"`
	Profiles      []knowledgeProfileListItem        `json:"profiles,omitempty"`
}

type knowledgeProfileSelection struct {
	tenantID           string
	projectID          string
	profileID          string
	expectedConfigHash string
}

type knowledgeProfileReloadRequest struct {
	SchemaVersion      string `json:"schema_version"`
	ExpectedConfigHash string `json:"expected_config_hash"`
	TenantID           string `json:"tenant_id,omitempty"`
	ProjectID          string `json:"project_id,omitempty"`
	ProfileID          string `json:"profile_id,omitempty"`
}

func runKnowledgeProfileValidate(ctx context.Context, options globalOptions, args []string) (knowledgeProfileValidateResponse, error) {
	var filePath string
	flags := newFlagSet("knowledge-profile validate")
	flags.StringVar(&filePath, "file", "", "knowledge-profile TOML file to validate")
	if err := flags.Parse(args); err != nil {
		return knowledgeProfileValidateResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return knowledgeProfileValidateResponse{}, badRequest("%v", err)
	}
	if err := ctx.Err(); err != nil {
		return knowledgeProfileValidateResponse{}, err
	}

	if filePath != "" {
		content, err := os.ReadFile(filePath)
		if err != nil {
			return invalidKnowledgeProfileValidation(err)
		}
		snapshot, err := kprofile.Compile(content)
		if err != nil {
			return invalidKnowledgeProfileValidation(err)
		}
		hash, err := kprofile.ConfigHash(snapshot)
		if err != nil {
			return invalidKnowledgeProfileValidation(err)
		}
		return knowledgeProfileValidateResponse{
			SchemaVersion: schemaVersion,
			Valid:         true,
			Errors:        []knowledgeProfileValidationError{},
			ConfigHash:    &hash,
		}, nil
	}

	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return knowledgeProfileValidateResponse{}, err
	}
	profiles, err := loadConfiguredKnowledgeProfiles(ctx, deployment)
	if err != nil {
		return invalidKnowledgeProfileValidation(err)
	}
	return knowledgeProfileValidateResponse{
		SchemaVersion: schemaVersion,
		Valid:         true,
		Errors:        []knowledgeProfileValidationError{},
		ConfigHash:    nil,
		Profiles:      knowledgeProfileListItems(profiles),
	}, nil
}

func runKnowledgeProfileList(ctx context.Context, options globalOptions, args []string) (knowledgeProfileListResponse, error) {
	flags := newFlagSet("knowledge-profile list")
	if err := flags.Parse(args); err != nil {
		return knowledgeProfileListResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return knowledgeProfileListResponse{}, badRequest("%v", err)
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return knowledgeProfileListResponse{}, err
	}
	profiles, err := loadConfiguredKnowledgeProfiles(ctx, deployment)
	if err != nil {
		return knowledgeProfileListResponse{}, apierr.New(apierr.CodeValidationFailed, err.Error())
	}
	return knowledgeProfileListResponse{
		SchemaVersion: schemaVersion,
		Profiles:      knowledgeProfileListItems(profiles),
	}, nil
}

func runKnowledgeProfileStatus(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	selection, err := parseKnowledgeProfileSelection("knowledge-profile status", args, false)
	if err != nil {
		return nil, err
	}
	if err := requireAdminToken(options); err != nil {
		return nil, err
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	applyKnowledgeProfileDefault(&selection, deployment)
	client, err := newAdminHTTPClient(options, deployment)
	if err != nil {
		return nil, err
	}
	var response json.RawMessage
	if err := client.doJSON(ctx, http.MethodGet, knowledgeProfileStatusPath(selection), nil, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func runKnowledgeProfileReload(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	selection, err := parseKnowledgeProfileSelection("knowledge-profile reload", args, true)
	if err != nil {
		return nil, err
	}
	if err := requireAdminToken(options); err != nil {
		return nil, err
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	applyKnowledgeProfileDefault(&selection, deployment)
	client, err := newAdminHTTPClient(options, deployment)
	if err != nil {
		return nil, err
	}

	if selection.expectedConfigHash == "" {
		var currentJSON json.RawMessage
		if err := client.doJSON(ctx, http.MethodGet, knowledgeProfileStatusPath(selection), nil, &currentJSON); err != nil {
			return nil, err
		}
		var current kprofile.Snapshot
		if err := json.Unmarshal(currentJSON, &current); err != nil {
			return nil, internalError("decode current knowledge profile status")
		}
		if current.ConfigHash == "" {
			return nil, internalError("current knowledge profile status returned no config_hash")
		}
		selection.expectedConfigHash = current.ConfigHash
	}

	var response json.RawMessage
	if err := client.doJSON(ctx, http.MethodPost, "/v1/admin/knowledge-profile/reload", knowledgeProfileReloadRequest{
		SchemaVersion:      schemaVersion,
		ExpectedConfigHash: selection.expectedConfigHash,
		TenantID:           selection.tenantID,
		ProjectID:          selection.projectID,
		ProfileID:          selection.profileID,
	}, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func parseKnowledgeProfileSelection(name string, args []string, reload bool) (knowledgeProfileSelection, error) {
	var selection knowledgeProfileSelection
	flags := newFlagSet(name)
	flags.StringVar(&selection.tenantID, "tenant", "", "tenant ID (defaults to the authenticated admin tenant)")
	flags.StringVar(&selection.projectID, "project", "", "optional project ID")
	flags.StringVar(&selection.profileID, "profile", "", "knowledge profile ID (defaults to the configured profile)")
	if reload {
		flags.StringVar(&selection.expectedConfigHash, "expected-config-hash", "", "optional expected config hash precondition")
	}
	if err := flags.Parse(args); err != nil {
		return knowledgeProfileSelection{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return knowledgeProfileSelection{}, badRequest("%v", err)
	}
	selection.tenantID = strings.TrimSpace(selection.tenantID)
	selection.projectID = strings.TrimSpace(selection.projectID)
	selection.profileID = strings.TrimSpace(selection.profileID)
	selection.expectedConfigHash = strings.TrimSpace(selection.expectedConfigHash)
	return selection, nil
}

func applyKnowledgeProfileDefault(selection *knowledgeProfileSelection, deployment *config.Config) {
	if selection.profileID == "" {
		selection.profileID = deployment.KnowledgeProfile.DefaultProfile
	}
}

func knowledgeProfileStatusPath(selection knowledgeProfileSelection) string {
	query := url.Values{}
	if selection.tenantID != "" {
		query.Set("tenant", selection.tenantID)
	}
	if selection.projectID != "" {
		query.Set("project", selection.projectID)
	}
	query.Set("profile", selection.profileID)
	return "/v1/admin/knowledge-profile/status?" + query.Encode()
}

func loadConfiguredKnowledgeProfiles(ctx context.Context, deployment *config.Config) ([]kprofile.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	profileConfig := deployment.KnowledgeProfile
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir:             profileConfig.ProfileDir,
		DefaultProfile:  profileConfig.DefaultProfile,
		TenantProfiles:  profileConfig.TenantProfiles,
		ProjectProfiles: profileConfig.ProjectProfiles,
	})
	if err != nil {
		return nil, err
	}
	profiles, err := provider.List(ctx)
	if err != nil {
		return nil, err
	}
	return profiles, nil
}

func knowledgeProfileListItems(profiles []kprofile.Snapshot) []knowledgeProfileListItem {
	items := make([]knowledgeProfileListItem, 0, len(profiles))
	for _, profile := range profiles {
		items = append(items, knowledgeProfileListItem{
			ProfileID:      profile.ProfileID,
			ProfileVersion: profile.ProfileVersion,
			ConfigHash:     profile.ConfigHash,
		})
	}
	return items
}

func invalidKnowledgeProfileValidation(cause error) (knowledgeProfileValidateResponse, error) {
	validationError := knowledgeProfileValidationError{
		Code:    "invalid_profile",
		Message: cause.Error(),
	}
	var parseError *toml.Error
	if errors.As(cause, &parseError) {
		validationError.Code = "invalid_toml"
		validationError.Line = parseError.Line
		if parseError.Message != "" {
			validationError.Message = parseError.Message
		}
	}
	response := knowledgeProfileValidateResponse{
		SchemaVersion: schemaVersion,
		Valid:         false,
		Errors:        []knowledgeProfileValidationError{validationError},
		ConfigHash:    nil,
	}
	return response, apierr.New(apierr.CodeValidationFailed, "knowledge profile validation failed").
		WithDetail("validation", response)
}
