package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
)

const maxAdminResponseBytes = 4 << 20

type adminHTTPClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newAdminHTTPClient(options globalOptions, deployment *config.Config) (*adminHTTPClient, error) {
	baseURL, err := resolveAdminURL(options.adminURL, deployment)
	if err != nil {
		return nil, err
	}
	return &adminHTTPClient{
		baseURL: baseURL,
		token:   strings.TrimSpace(options.adminToken),
		http: &http.Client{
			Timeout: options.timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func resolveAdminURL(override string, deployment *config.Config) (string, error) {
	rawURL := strings.TrimSpace(override)
	if rawURL == "" {
		if deployment == nil {
			return "", badRequest("admin URL requires a validated configuration")
		}
		listen, err := deployment.Services.Qaqd.AdminListenAddress()
		if err != nil {
			return "", badRequest("derive qaqd admin URL: %v", err)
		}
		rawURL = "http://" + listen
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || parsed.Opaque != "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", badRequest("admin-url must be an absolute http(s) URL without user info, query, or fragment")
	}
	host := parsed.Hostname()
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(strings.TrimSpace(host), "localhost") || (ip != nil && ip.IsLoopback())
	if parsed.Scheme != "https" && !loopback {
		return "", badRequest("non-loopback admin-url requires https")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func requireAdminToken(options globalOptions) error {
	if strings.TrimSpace(options.adminToken) == "" {
		return apierr.New(apierr.CodeUnauthorized, "admin token is required; set --admin-token or QAQ_ADMIN_TOKEN")
	}
	return nil
}

func (c *adminHTTPClient) doJSON(ctx context.Context, method, path string, request, response any) error {
	data, err := c.doJSONRaw(ctx, method, path, request)
	if err != nil {
		return err
	}
	if response == nil {
		return nil
	}
	if err := json.Unmarshal(data, response); err != nil {
		return internalError("admin response was not valid JSON")
	}
	return nil
}

func (c *adminHTTPClient) doJSONRaw(ctx context.Context, method, path string, request any) ([]byte, error) {
	if c == nil {
		return nil, internalError("admin HTTP client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if method != http.MethodGet && method != http.MethodPost {
		return nil, internalError("unsupported admin HTTP method")
	}

	var body io.Reader
	if request != nil {
		encoded, err := json.Marshal(request)
		if err != nil {
			return nil, internalError("encode admin request")
		}
		body = bytes.NewReader(encoded)
	}
	endpoint := strings.TrimRight(c.baseURL, "/") + "/" + strings.TrimLeft(path, "/")
	httpRequest, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, internalError("build admin request")
	}
	httpRequest.Header.Set("Accept", "application/json")
	httpRequest.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+c.token)
	}

	client := c.http
	if client == nil {
		client = &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	httpResponse, err := client.Do(httpRequest)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, apierr.New(apierr.CodeRequestTimeout, "admin request timeout")
		}
		if errors.Is(err, context.Canceled) {
			return nil, apierr.New(apierr.CodeRequestTimeout, "admin request canceled")
		}
		var networkError net.Error
		if errors.As(err, &networkError) && networkError.Timeout() {
			return nil, apierr.New(apierr.CodeRequestTimeout, "admin request timeout")
		}
		return nil, apierr.New(apierr.CodeInternal, redactAdminSecret("admin request failed: "+err.Error(), c.token))
	}
	defer func() { _ = httpResponse.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(httpResponse.Body, maxAdminResponseBytes+1))
	if err != nil {
		return nil, apierr.New(apierr.CodeInternal, redactAdminSecret("read admin response: "+err.Error(), c.token))
	}
	if httpResponse.StatusCode < http.StatusOK || httpResponse.StatusCode >= http.StatusMultipleChoices {
		if len(data) > maxAdminResponseBytes {
			return nil, adminHTTPStatusError(httpResponse.StatusCode)
		}
		return nil, decodeAdminError(httpResponse.StatusCode, data, c.token)
	}
	if len(data) > maxAdminResponseBytes {
		return nil, internalError("admin response exceeded size limit")
	}
	return data, nil
}

func decodeAdminError(status int, data []byte, token string) error {
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(data, &envelope); err == nil && envelope.Error != nil && envelope.Error.Code != "" {
		sanitizeAdminError(envelope.Error, token)
		return envelope.Error
	}
	return adminHTTPStatusError(status)
}

func adminHTTPStatusError(status int) error {
	code := apierr.CodeInternal
	switch status {
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType:
		code = apierr.CodeBadRequest
	case http.StatusUnauthorized:
		code = apierr.CodeUnauthorized
	case http.StatusForbidden:
		code = apierr.CodeForbidden
	case http.StatusNotFound:
		code = apierr.CodeNotFound
	case http.StatusConflict:
		code = apierr.CodeConflict
	case http.StatusTooManyRequests:
		code = apierr.CodeRateLimited
	case http.StatusGatewayTimeout:
		code = apierr.CodeRequestTimeout
	}
	return apierr.New(code, fmt.Sprintf("admin request failed with HTTP %d", status))
}

func sanitizeAdminError(apiError *apierr.Error, token string) {
	if apiError == nil || token == "" {
		return
	}
	apiError.Code = apierr.Code(redactAdminSecret(string(apiError.Code), token))
	apiError.Message = redactAdminSecret(apiError.Message, token)
	apiError.RequestID = redactAdminSecret(apiError.RequestID, token)
	apiError.Details, _ = redactAdminValue(apiError.Details, token).(map[string]any)
}

func redactAdminValue(value any, token string) any {
	switch typed := value.(type) {
	case string:
		return redactAdminSecret(typed, token)
	case map[string]any:
		for key, item := range typed {
			typed[key] = redactAdminValue(item, token)
		}
		return typed
	case []any:
		for index, item := range typed {
			typed[index] = redactAdminValue(item, token)
		}
		return typed
	default:
		return value
	}
}

func redactAdminSecret(value, token string) string {
	if token == "" {
		return value
	}
	return strings.ReplaceAll(value, token, "[REDACTED]")
}
