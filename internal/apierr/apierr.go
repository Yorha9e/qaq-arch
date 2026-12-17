package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
)

// Code is the stable machine-readable error code shared by HTTP and gRPC APIs.
type Code string

const (
	CodeUnauthorized         Code = "unauthorized"
	CodeForbidden            Code = "forbidden"
	CodeBadRequest           Code = "bad_request"
	CodeUnsupportedFilter    Code = "unsupported_filter"
	CodeUnsupportedFormat    Code = "unsupported_format"
	CodeValidationFailed     Code = "validation_failed"
	CodeNotFound             Code = "not_found"
	CodeConflict             Code = "conflict"
	CodeVersionConflict      Code = "version_conflict"
	CodeIdempotencyConflict  Code = "idempotency_conflict"
	CodeAmbiguousSourceRef   Code = "ambiguous_source_ref"
	CodeRateLimited          Code = "rate_limited"
	CodeWorkerUnavailable    Code = "worker_unavailable"
	CodeIndexUnavailable     Code = "index_unavailable"
	CodeEmbeddingUnavailable Code = "embedding_unavailable"
	CodeFactStoreUnavailable Code = "fact_store_unavailable"
	CodeRequestTimeout       Code = "request_timeout"
	CodeEmbeddingTimeout     Code = "embedding_timeout"
	CodeLegacySyncTimeout    Code = "legacy_sync_timeout"
	CodeInternal             Code = "internal"
)

// SchemaVersion is the current HTTP/JSON contract version.
const SchemaVersion = "1"

// HTTPEnvelope is the versioned HTTP error body. The nested error object keeps
// compatibility with legacy clients while schema_version enables strict new
// clients to validate the response.
type HTTPEnvelope struct {
	SchemaVersion string `json:"schema_version"`
	Error         *Error `json:"error"`
}

// Error is the authoritative error envelope.
type Error struct {
	Code      Code           `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	RequestID string         `json:"request_id"`
	Details   map[string]any `json:"details"`

	cause error
}

// New constructs an Error with the default retryability for code.
func New(code Code, message string) *Error {
	return &Error{
		Code:      code,
		Message:   message,
		Retryable: retryable(code),
		Details:   make(map[string]any),
	}
}

func retryable(code Code) bool {
	switch code {
	case CodeRateLimited,
		CodeWorkerUnavailable,
		CodeIndexUnavailable,
		CodeEmbeddingUnavailable,
		CodeFactStoreUnavailable,
		CodeRequestTimeout,
		CodeEmbeddingTimeout,
		CodeLegacySyncTimeout,
		CodeInternal:
		return true
	default:
		return false
	}
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Message
}

// Unwrap returns the original cause, when the error was converted by FromError.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// WithRequestID sets the request ID and returns e for chaining.
func (e *Error) WithRequestID(requestID string) *Error {
	if e != nil {
		e.RequestID = requestID
	}
	return e
}

// WithDetail adds a structured diagnostic value and returns e for chaining.
func (e *Error) WithDetail(key string, value any) *Error {
	if e == nil {
		return nil
	}
	if e.Details == nil {
		e.Details = make(map[string]any)
	}
	e.Details[key] = value
	return e
}

// Status maps a stable error code to its HTTP status.
func Status(code Code) int {
	switch code {
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeForbidden:
		return http.StatusForbidden
	case CodeBadRequest, CodeUnsupportedFilter, CodeUnsupportedFormat, CodeValidationFailed:
		return http.StatusBadRequest
	case CodeNotFound:
		return http.StatusNotFound
	case CodeConflict, CodeVersionConflict, CodeIdempotencyConflict, CodeAmbiguousSourceRef:
		return http.StatusConflict
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeWorkerUnavailable, CodeIndexUnavailable, CodeEmbeddingUnavailable, CodeFactStoreUnavailable:
		return http.StatusServiceUnavailable
	case CodeRequestTimeout, CodeEmbeddingTimeout, CodeLegacySyncTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

// FromError converts err to an *Error without discarding an existing envelope.
func FromError(err error, requestID string) *Error {
	if err == nil {
		return nil
	}

	var known *Error
	if errors.As(err, &known) && known != nil {
		if requestID == "" || known.RequestID == requestID {
			return known
		}
		clone := *known
		clone.RequestID = requestID
		if known.Details != nil {
			clone.Details = make(map[string]any, len(known.Details))
			for key, value := range known.Details {
				clone.Details[key] = value
			}
		}
		return &clone
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return wrap(CodeRequestTimeout, "request deadline exceeded", requestID, err)
	}
	if errors.Is(err, context.Canceled) {
		return wrap(CodeRequestTimeout, "request canceled", requestID, err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return wrap(CodeRequestTimeout, "request timeout", requestID, err)
	}
	return wrap(CodeInternal, err.Error(), requestID, err)
}

func wrap(code Code, message, requestID string, cause error) *Error {
	return &Error{
		Code:      code,
		Message:   message,
		Retryable: retryable(code),
		RequestID: requestID,
		Details:   make(map[string]any),
		cause:     cause,
	}
}

// WriteHTTP writes the authoritative JSON error envelope.
func WriteHTTP(w http.ResponseWriter, requestID string, err error) {
	envelope := FromError(err, requestID)
	if envelope == nil {
		envelope = New(CodeInternal, "internal error").WithRequestID(requestID)
	}
	if envelope.Details == nil {
		clone := *envelope
		clone.Details = make(map[string]any)
		envelope = &clone
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(Status(envelope.Code))
	_ = json.NewEncoder(w).Encode(HTTPEnvelope{SchemaVersion: SchemaVersion, Error: envelope})
}

// LegacyStatus preserves the old synchronous adapter's HTTP semantics.
func LegacyStatus(err error) (int, *Error) {
	envelope := FromError(err, "")
	if envelope == nil {
		return http.StatusInternalServerError, New(CodeInternal, "internal error")
	}
	return Status(envelope.Code), envelope
}

// String is useful in diagnostics without changing the wire code.
func (c Code) String() string { return string(c) }

// Format supports wrapped errors while keeping the stable code visible.
func (e *Error) Format(state fmt.State, verb rune) {
	if e == nil {
		_, _ = state.Write([]byte("<nil>"))
		return
	}
	_, _ = fmt.Fprint(state, e.Error())
}
