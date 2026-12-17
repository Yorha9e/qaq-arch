package transport

import (
	"context"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const traceParentHeader = "traceparent"

// TraceParentFromContext returns the W3C traceparent for the valid span in ctx.
// It returns an empty string when ctx is nil or has no valid span context.
func TraceParentFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier.Get(traceParentHeader)
}

// TraceContextUnaryClientInterceptor injects the current W3C traceparent into
// outgoing gRPC metadata while preserving all existing metadata.
func TraceContextUnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, request, response any, connection *grpc.ClientConn, invoker grpc.UnaryInvoker, options ...grpc.CallOption) error {
		if ctx == nil {
			ctx = context.Background()
		}
		traceParent := TraceParentFromContext(ctx)
		if traceParent == "" {
			return invoker(ctx, method, request, response, connection, options...)
		}
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set(traceParentHeader, traceParent)
		return invoker(metadata.NewOutgoingContext(ctx, md), method, request, response, connection, options...)
	}
}

func withRemoteSpanContext(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	extracted := propagation.TraceContext{}.Extract(context.Background(), carrier)
	spanContext := trace.SpanContextFromContext(extracted)
	if !spanContext.IsValid() {
		return ctx
	}
	return trace.ContextWithRemoteSpanContext(ctx, spanContext)
}

type grpcMetadataCarrier metadata.MD

func (carrier grpcMetadataCarrier) Get(key string) string {
	return firstMetadataValue(metadata.MD(carrier), key)
}

func (carrier grpcMetadataCarrier) Set(key, value string) {
	metadata.MD(carrier).Set(key, value)
}

func (carrier grpcMetadataCarrier) Keys() []string {
	keys := make([]string, 0, len(carrier))
	for key := range carrier {
		keys = append(keys, key)
	}
	return keys
}
