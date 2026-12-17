package transport

import (
	"errors"
	"reflect"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestAPIErrorGRPCRoundTripPreservesEnvelope(t *testing.T) {
	original := apierr.New(apierr.CodeEmbeddingUnavailable, "embedding unavailable")
	original.Retryable = false
	original.RequestID = "req-7"
	original.Details = map[string]any{
		"upstream": "embedding",
		"nested": map[string]any{
			"enabled": false,
			"values":  []any{"a", "b"},
		},
	}

	grpcStatus := ToGRPCStatus(original)
	if grpcStatus.Code() != codes.Unavailable {
		t.Fatalf("gRPC code = %v, want unavailable", grpcStatus.Code())
	}
	converted := FromGRPCStatus(grpcStatus)
	var envelope *apierr.Error
	if !errors.As(converted, &envelope) {
		t.Fatalf("converted error = %T, want *apierr.Error", converted)
	}
	if envelope.Code != original.Code || envelope.Message != original.Message || envelope.Retryable != original.Retryable || envelope.RequestID != original.RequestID {
		t.Fatalf("envelope fields changed: got %+v want %+v", envelope, original)
	}
	if !reflect.DeepEqual(envelope.Details, original.Details) {
		t.Fatalf("details changed: got %#v want %#v", envelope.Details, original.Details)
	}
}

func TestRawGRPCStatusMapsToAPIError(t *testing.T) {
	converted := FromGRPCStatus(status.New(codes.NotFound, "missing"), "req-fallback")
	var envelope *apierr.Error
	if !errors.As(converted, &envelope) {
		t.Fatalf("converted error = %T, want *apierr.Error", converted)
	}
	if envelope.Code != apierr.CodeNotFound || envelope.Message != "missing" || envelope.RequestID != "req-fallback" || envelope.Retryable {
		t.Fatalf("unexpected mapped error: %+v", envelope)
	}
}

func TestErrorStatusAliases(t *testing.T) {
	original := apierr.New(apierr.CodeForbidden, "denied").WithRequestID("req-1")
	if got := StatusFromError(original); got.Code() != codes.PermissionDenied {
		t.Fatalf("StatusFromError code = %v", got.Code())
	}
	converted := ErrorFromStatus(ToGRPCStatus(original))
	var envelope *apierr.Error
	if !errors.As(converted, &envelope) || envelope.Code != apierr.CodeForbidden || envelope.RequestID != "req-1" {
		t.Fatalf("ErrorFromStatus = %+v", converted)
	}
}

func TestErrorRoundTripPreservesEnvelopeWithNilDetails(t *testing.T) {
	original := &apierr.Error{Code: apierr.CodeForbidden, Message: "denied", RequestID: "req-nil-details"}
	converted := FromGRPCStatus(ToGRPCStatus(original))
	var envelope *apierr.Error
	if !errors.As(converted, &envelope) {
		t.Fatalf("converted error = %T, want *apierr.Error", converted)
	}
	if envelope.Code != original.Code || envelope.Message != original.Message || envelope.RequestID != original.RequestID || envelope.Retryable != original.Retryable {
		t.Fatalf("envelope fields changed: got %+v want %+v", envelope, original)
	}
	if envelope.Details == nil {
		t.Fatal("details were not restored as an empty object")
	}
}
