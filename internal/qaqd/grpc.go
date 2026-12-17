package qaqd

import (
	"context"

	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// OutgoingMetadataInterceptor propagates correlation IDs, W3C trace context,
// and, only in explicit insecure_dev mode, the qaqd service identity expected
// by qaq-index/qaq-worker.
func OutgoingMetadataInterceptor(authMode string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if ctx == nil {
			ctx = context.Background()
		}
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set("x-request-id", transport.RequestIDFromContext(ctx))
		md.Set("x-trace-id", transport.TraceIDFromContext(ctx))
		if traceParent := transport.TraceParentFromContext(ctx); traceParent != "" {
			md.Set("traceparent", traceParent)
		}
		if authMode == transport.AuthModeInsecureDev {
			md.Set(transport.ServiceIdentityMetadata, transport.ServiceQAQD)
		}
		ctx = metadata.NewOutgoingContext(ctx, md)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
