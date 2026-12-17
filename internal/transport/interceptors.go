package transport

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const (
	// ServiceIdentityMetadata is accepted only by insecure_dev servers.
	ServiceIdentityMetadata = "x-qaq-service-identity"
	requestIDMetadata       = "x-request-id"
	traceIDMetadata         = "x-trace-id"
)

// IdentityConfig selects how a unary server authenticates service callers.
type IdentityConfig struct {
	Environment string
	AuthMode    string
}

// UnaryServerInterceptor combines request correlation, service identity
// authentication, and authoritative error mapping for unary gRPC methods.
func UnaryServerInterceptor(config IdentityConfig) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx = grpcRequestContext(ctx)
		serviceIdentity, err := authenticatedServiceIdentity(ctx, config)
		if err != nil {
			return nil, ToGRPCStatus(err).Err()
		}
		ctx = WithServiceIdentity(ctx, serviceIdentity)
		response, err := handler(ctx, request)
		if err == nil {
			return response, nil
		}
		requestID := RequestIDFromContext(ctx)
		var grpcError interface{ GRPCStatus() *status.Status }
		if errors.As(err, &grpcError) {
			err = FromGRPCStatus(grpcError.GRPCStatus(), requestID)
		}
		return nil, ToGRPCStatus(apierr.FromError(err, requestID)).Err()
	}
}

// GRPCObserver receives low-cardinality unary RPC metrics after the final
// interceptor in the chain has mapped the business error to a gRPC status.
type GRPCObserver interface {
	ObserveGRPC(method, statusCode string, duration time.Duration)
}

// UnaryServerTelemetryInterceptor records the RPC method, final gRPC status,
// and duration without observing request or response payloads.
func UnaryServerTelemetryInterceptor(observer GRPCObserver) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if observer == nil {
			return handler(ctx, request)
		}
		started := time.Now()
		response, err := handler(ctx, request)
		observer.ObserveGRPC(info.FullMethod, status.Code(err).String(), time.Since(started))
		return response, err
	}
}

// IdentityUnaryServerInterceptor authenticates and injects the mTLS service
// identity, or the explicit metadata identity in insecure_dev mode.
func IdentityUnaryServerInterceptor(config IdentityConfig) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		serviceIdentity, err := authenticatedServiceIdentity(ctx, config)
		if err != nil {
			return nil, ToGRPCStatus(err).Err()
		}
		return handler(WithServiceIdentity(ctx, serviceIdentity), request)
	}
}

// ErrorUnaryServerInterceptor maps handler errors to QAQ gRPC statuses.
func ErrorUnaryServerInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		response, err := handler(ctx, request)
		if err == nil {
			return response, nil
		}
		requestID := RequestIDFromContext(ctx)
		var grpcError interface{ GRPCStatus() *status.Status }
		if errors.As(err, &grpcError) {
			err = FromGRPCStatus(grpcError.GRPCStatus(), requestID)
		}
		return nil, ToGRPCStatus(apierr.FromError(err, requestID)).Err()
	}
}

// ErrorUnaryClientInterceptor restores QAQ error envelopes on gRPC clients.
func ErrorUnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, request, response any, connection *grpc.ClientConn, invoker grpc.UnaryInvoker, options ...grpc.CallOption) error {
		err := invoker(ctx, method, request, response, connection, options...)
		if err == nil {
			return nil
		}
		return FromGRPCStatus(status.Convert(err), RequestIDFromContext(ctx))
	}
}

func authenticatedServiceIdentity(ctx context.Context, config IdentityConfig) (string, error) {
	if config.AuthMode == AuthModeInsecureDev {
		if config.Environment != "dev" {
			return "", apierr.New(apierr.CodeUnauthorized, "insecure_dev service identity is only allowed in dev")
		}
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return "", apierr.New(apierr.CodeUnauthorized, "missing service identity")
		}
		values := md.Get(ServiceIdentityMetadata)
		if len(values) != 1 || !validIdentifier(values[0]) {
			return "", apierr.New(apierr.CodeUnauthorized, "invalid or missing x-qaq-service-identity metadata")
		}
		return values[0], nil
	}

	if config.AuthMode != AuthModeMTLS && config.AuthMode != AuthModeLocalCert {
		return "", apierr.New(apierr.CodeUnauthorized, "unsupported service authentication mode")
	}
	serviceIdentity, err := serviceIdentityFromMTLS(ctx)
	if err != nil {
		return "", err
	}
	if !validIdentifier(serviceIdentity) {
		return "", apierr.New(apierr.CodeUnauthorized, "mTLS certificate has an invalid service identity")
	}
	return serviceIdentity, nil
}

func serviceIdentityFromMTLS(ctx context.Context) (string, error) {
	remote, ok := peer.FromContext(ctx)
	if !ok || remote == nil {
		return "", apierr.New(apierr.CodeUnauthorized, "missing gRPC peer")
	}
	tlsInfo, ok := remote.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return "", apierr.New(apierr.CodeUnauthorized, "gRPC peer is not authenticated with mTLS")
	}
	if len(tlsInfo.State.VerifiedChains) == 0 || len(tlsInfo.State.VerifiedChains[0]) == 0 {
		return "", apierr.New(apierr.CodeUnauthorized, "gRPC peer has no verified certificate chain")
	}
	certificate := tlsInfo.State.VerifiedChains[0][0]
	if certificate == nil {
		return "", apierr.New(apierr.CodeUnauthorized, "gRPC peer certificate is missing")
	}
	if serviceIdentity := strings.TrimSpace(certificate.Subject.CommonName); serviceIdentity != "" {
		return serviceIdentity, nil
	}
	for _, uri := range certificate.URIs {
		if uri != nil && strings.TrimSpace(uri.String()) != "" {
			return uri.String(), nil
		}
	}
	if len(certificate.DNSNames) > 0 {
		return certificate.DNSNames[0], nil
	}
	return "", apierr.New(apierr.CodeUnauthorized, "mTLS certificate has no service identity")
}

func grpcRequestContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	md, _ := metadata.FromIncomingContext(ctx)
	ctx = withRemoteSpanContext(ctx, grpcMetadataCarrier(md))
	requestID := firstMetadataValue(md, requestIDMetadata)
	if !validIdentifier(requestID) {
		requestID = newID()
	}
	traceID := firstMetadataValue(md, traceIDMetadata)
	if !validIdentifier(traceID) {
		traceID = traceIDFromTraceparent(firstMetadataValue(md, "traceparent"))
	}
	if !validIdentifier(traceID) {
		traceID = newID()
	}
	ctx = WithRequestID(ctx, requestID)
	return WithTraceID(ctx, traceID)
}

func firstMetadataValue(md metadata.MD, key string) string {
	if md == nil {
		return ""
	}
	values := md.Get(key)
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(values[0])
}

func traceIDFromTraceparent(traceparent string) string {
	parts := strings.Split(traceparent, "-")
	if len(parts) != 4 || parts[0] != "00" || len(parts[1]) != 32 {
		return ""
	}
	for _, char := range parts[1] {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return ""
		}
	}
	if strings.Trim(parts[1], "0") == "" {
		return ""
	}
	return parts[1]
}

func validIdentifier(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			continue
		}
		switch char {
		case '.', '_', ':', '-':
			continue
		default:
			return false
		}
	}
	return true
}

// ServiceIdentityMetadataContext is a small helper for callers that need to
// construct dev metadata without importing the metadata package directly.
func ServiceIdentityMetadataContext(ctx context.Context, serviceIdentity string) context.Context {
	return metadata.NewOutgoingContext(ctx, metadata.Pairs(ServiceIdentityMetadata, serviceIdentity))
}
