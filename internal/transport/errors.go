package transport

import (
	"errors"

	"github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

// ToGRPCStatus converts an application error to a gRPC status while retaining
// the authoritative QAQ error envelope in status details.
func ToGRPCStatus(err error) *status.Status {
	if err == nil {
		return nil
	}
	var grpcError interface{ GRPCStatus() *status.Status }
	if errors.As(err, &grpcError) {
		if converted := grpcError.GRPCStatus(); converted != nil && converted.Code() != codes.OK {
			return converted
		}
		return nil
	}

	envelope := apierr.FromError(err, "")
	message := envelope.Message
	if message == "" {
		message = string(envelope.Code)
	}
	grpcStatus := status.New(apiCodeToGRPCCode(envelope.Code), message)
	details := &structpb.Struct{Fields: make(map[string]*structpb.Value)}
	if envelope.Details != nil {
		if converted, detailErr := structpb.NewStruct(envelope.Details); detailErr == nil {
			details = converted
		}
	}
	wire := &commonv1.ErrorEnvelope{
		Code:      string(envelope.Code),
		Message:   envelope.Message,
		Retryable: envelope.Retryable,
		RequestId: envelope.RequestID,
		Details:   details,
	}
	if withDetails, detailErr := grpcStatus.WithDetails(wire); detailErr == nil {
		return withDetails
	}
	return grpcStatus
}

// FromGRPCStatus converts a gRPC status to an application error. When the
// status carries a QAQ ErrorEnvelope, every envelope field is restored.
// requestID optionally overrides an empty envelope request ID.
func FromGRPCStatus(grpcStatus *status.Status, requestID ...string) error {
	if grpcStatus == nil || grpcStatus.Code() == codes.OK {
		return nil
	}
	fallbackRequestID := ""
	if len(requestID) > 0 {
		fallbackRequestID = requestID[0]
	}
	for _, detail := range grpcStatus.Details() {
		envelope, ok := detail.(*commonv1.ErrorEnvelope)
		if !ok || envelope == nil {
			continue
		}
		converted := &apierr.Error{
			Code:      apierr.Code(envelope.GetCode()),
			Message:   envelope.GetMessage(),
			Retryable: envelope.GetRetryable(),
			RequestID: envelope.GetRequestId(),
			Details:   envelope.GetDetails().AsMap(),
		}
		if converted.Details == nil {
			converted.Details = make(map[string]any)
		}
		if converted.RequestID == "" {
			converted.RequestID = fallbackRequestID
		}
		if converted.Code == "" {
			converted.Code = grpcCodeToAPICode(grpcStatus.Code())
		}
		return converted
	}

	converted := apierr.New(grpcCodeToAPICode(grpcStatus.Code()), grpcStatus.Message())
	converted.RequestID = fallbackRequestID
	return converted
}

// StatusFromError is an alias for ToGRPCStatus.
func StatusFromError(err error) *status.Status { return ToGRPCStatus(err) }

// ErrorFromStatus is an alias for FromGRPCStatus.
func ErrorFromStatus(grpcStatus *status.Status, requestID ...string) error {
	return FromGRPCStatus(grpcStatus, requestID...)
}

func apiCodeToGRPCCode(code apierr.Code) codes.Code {
	switch code {
	case apierr.CodeUnauthorized:
		return codes.Unauthenticated
	case apierr.CodeForbidden:
		return codes.PermissionDenied
	case apierr.CodeBadRequest, apierr.CodeUnsupportedFilter, apierr.CodeUnsupportedFormat, apierr.CodeValidationFailed:
		return codes.InvalidArgument
	case apierr.CodeNotFound:
		return codes.NotFound
	case apierr.CodeConflict, apierr.CodeVersionConflict, apierr.CodeIdempotencyConflict, apierr.CodeAmbiguousSourceRef:
		return codes.AlreadyExists
	case apierr.CodeRateLimited:
		return codes.ResourceExhausted
	case apierr.CodeWorkerUnavailable, apierr.CodeIndexUnavailable, apierr.CodeEmbeddingUnavailable, apierr.CodeFactStoreUnavailable:
		return codes.Unavailable
	case apierr.CodeRequestTimeout, apierr.CodeEmbeddingTimeout, apierr.CodeLegacySyncTimeout:
		return codes.DeadlineExceeded
	default:
		return codes.Internal
	}
}

func grpcCodeToAPICode(code codes.Code) apierr.Code {
	switch code {
	case codes.Unauthenticated:
		return apierr.CodeUnauthorized
	case codes.PermissionDenied:
		return apierr.CodeForbidden
	case codes.InvalidArgument, codes.OutOfRange, codes.Unimplemented:
		return apierr.CodeBadRequest
	case codes.NotFound:
		return apierr.CodeNotFound
	case codes.AlreadyExists, codes.Aborted, codes.FailedPrecondition:
		return apierr.CodeConflict
	case codes.ResourceExhausted:
		return apierr.CodeRateLimited
	case codes.Unavailable:
		return apierr.CodeWorkerUnavailable
	case codes.DeadlineExceeded, codes.Canceled:
		return apierr.CodeRequestTimeout
	default:
		return apierr.CodeInternal
	}
}
