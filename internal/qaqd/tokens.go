package qaqd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/identity"
)

type tokenDocument struct {
	Token  string         `json:"token"`
	Claims tokenClaimsDTO `json:"claims"`
}

type tokenClaimsDTO struct {
	Subject     string   `json:"subject"`
	TenantID    string   `json:"tenant_id"`
	Projects    []string `json:"projects"`
	Orgs        []string `json:"orgs"`
	Scopes      []string `json:"scopes"`
	GlobalWrite bool     `json:"global_write"`
	AllAccess   bool     `json:"all_access"`
}

// ParseTokensJSON parses the QAQ_TOKENS_JSON format into static identities.
func ParseTokensJSON(data []byte) ([]identity.Token, error) {
	var documents []tokenDocument
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&documents); err != nil {
		return nil, fmt.Errorf("qaqd: decode tokens: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("qaqd: tokens must contain one JSON value")
	}
	if len(documents) == 0 {
		return nil, fmt.Errorf("qaqd: at least one static token is required")
	}
	tokens := make([]identity.Token, 0, len(documents))
	for index, document := range documents {
		if strings.TrimSpace(document.Token) == "" {
			return nil, fmt.Errorf("qaqd: token %d is empty", index)
		}
		if strings.TrimSpace(document.Claims.Subject) == "" {
			return nil, fmt.Errorf("qaqd: token %d has no subject", index)
		}
		tokens = append(tokens, identity.Token{
			Token: document.Token,
			Claims: identity.Claims{
				Subject:     document.Claims.Subject,
				TenantID:    document.Claims.TenantID,
				Projects:    append([]string(nil), document.Claims.Projects...),
				Orgs:        append([]string(nil), document.Claims.Orgs...),
				Scopes:      append([]string(nil), document.Claims.Scopes...),
				GlobalWrite: document.Claims.GlobalWrite,
				AllAccess:   document.Claims.AllAccess,
			},
		})
	}
	return tokens, nil
}
