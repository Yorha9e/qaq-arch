package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

type configDocumentResponse struct {
	SchemaVersion string `json:"schema_version"`
	ConfigHash    string `json:"config_hash"`
	PolicyID      string `json:"policy_id"`
	PolicyVersion string `json:"policy_version"`
	ContentType   string `json:"content_type"`
	Content       string `json:"content"`
}

type configReloadRequest struct {
	SchemaVersion      string `json:"schema_version"`
	ExpectedConfigHash string `json:"expected_config_hash"`
	ContentType        string `json:"content_type"`
	Content            string `json:"content"`
}

func runConfigReload(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	var filePath string
	var expectedHash string
	flags := newFlagSet("config reload")
	flags.StringVar(&filePath, "file", "", "candidate deployment TOML file")
	flags.StringVar(&expectedHash, "expected-config-hash", "", "optional active config hash precondition")
	if err := flags.Parse(args); err != nil {
		return nil, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return nil, badRequest("%v", err)
	}
	filePath = strings.TrimSpace(filePath)
	expectedHash = strings.TrimSpace(expectedHash)
	if filePath == "" {
		return nil, badRequest("--file is required")
	}
	if err := requireAdminToken(options); err != nil {
		return nil, err
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, badRequest("read config file: %v", err)
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	client, err := newAdminHTTPClient(options, deployment)
	if err != nil {
		return nil, err
	}
	if expectedHash == "" {
		var current configDocumentResponse
		if err := client.doJSON(ctx, http.MethodGet, "/v1/admin/config", nil, &current); err != nil {
			return nil, err
		}
		if current.ConfigHash == "" {
			return nil, internalError("active config response did not include config_hash")
		}
		expectedHash = current.ConfigHash
	}
	var response json.RawMessage
	if err := client.doJSON(ctx, http.MethodPost, "/v1/admin/config/reload", configReloadRequest{
		SchemaVersion:      schemaVersion,
		ExpectedConfigHash: expectedHash,
		ContentType:        "application/toml",
		Content:            string(content),
	}, &response); err != nil {
		return nil, err
	}
	return response, nil
}
