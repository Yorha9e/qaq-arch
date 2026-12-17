package apierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStatusMapping(t *testing.T) {
	tests := map[Code]int{
		CodeUnauthorized:         http.StatusUnauthorized,
		CodeForbidden:            http.StatusForbidden,
		CodeBadRequest:           http.StatusBadRequest,
		CodeUnsupportedFilter:    http.StatusBadRequest,
		CodeUnsupportedFormat:    http.StatusBadRequest,
		CodeValidationFailed:     http.StatusBadRequest,
		CodeNotFound:             http.StatusNotFound,
		CodeConflict:             http.StatusConflict,
		CodeVersionConflict:      http.StatusConflict,
		CodeIdempotencyConflict:  http.StatusConflict,
		CodeAmbiguousSourceRef:   http.StatusConflict,
		CodeRateLimited:          http.StatusTooManyRequests,
		CodeWorkerUnavailable:    http.StatusServiceUnavailable,
		CodeIndexUnavailable:     http.StatusServiceUnavailable,
		CodeEmbeddingUnavailable: http.StatusServiceUnavailable,
		CodeFactStoreUnavailable: http.StatusServiceUnavailable,
		CodeRequestTimeout:       http.StatusGatewayTimeout,
		CodeEmbeddingTimeout:     http.StatusGatewayTimeout,
		CodeLegacySyncTimeout:    http.StatusGatewayTimeout,
		CodeInternal:             http.StatusInternalServerError,
		Code("unknown"):          http.StatusInternalServerError,
	}
	for code, want := range tests {
		if got := Status(code); got != want {
			t.Errorf("Status(%q) = %d, want %d", code, got, want)
		}
	}
}

func TestErrorChainAndDetails(t *testing.T) {
	cause := errors.New("boom")
	converted := FromError(fmt.Errorf("wrapped: %w", cause), "req-1")
	if converted.Code != CodeInternal || !converted.Retryable {
		t.Fatalf("unexpected conversion: %+v", converted)
	}
	if !errors.Is(converted, cause) {
		t.Fatal("Unwrap did not preserve the cause")
	}
	converted.WithDetail("job_id", "job-1")
	if converted.Details["job_id"] != "job-1" {
		t.Fatal("WithDetail did not store the value")
	}
	if got := converted.Error(); got != "internal: wrapped: boom" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestFromErrorPreservesKnownEnvelope(t *testing.T) {
	original := New(CodeVersionConflict, "stale").WithDetail("expected", 2).WithRequestID("old")
	wrapped := fmt.Errorf("outer: %w", original)
	got := FromError(wrapped, "new")
	if got.Code != CodeVersionConflict || got.Message != "stale" || got.RequestID != "new" {
		t.Fatalf("known envelope was not preserved: %+v", got)
	}
	if got.Details["expected"] != 2 {
		t.Fatalf("details were lost: %+v", got.Details)
	}
	if original.RequestID != "old" {
		t.Fatal("FromError mutated the original error")
	}
}

func TestWriteHTTPAndLegacyStatus(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteHTTP(recorder, "req-2", New(CodeForbidden, "denied"))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d", recorder.Code)
	}
	var envelope HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.SchemaVersion != SchemaVersion || envelope.Error == nil {
		t.Fatalf("unexpected HTTP envelope: %+v", envelope)
	}
	if envelope.Error.Code != CodeForbidden || envelope.Error.RequestID != "req-2" || envelope.Error.Details == nil {
		t.Fatalf("unexpected error detail: %+v", envelope.Error)
	}

	status, legacy := LegacyStatus(New(CodeLegacySyncTimeout, "timeout").WithDetail("job_id", "job-9"))
	if status != http.StatusGatewayTimeout || legacy.Code != CodeLegacySyncTimeout {
		t.Fatalf("legacy mapping = %d, %+v", status, legacy)
	}
}
