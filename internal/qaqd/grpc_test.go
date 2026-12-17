package qaqd

import (
	"context"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/transport"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

func TestOutgoingMetadataInterceptorPropagatesTraceContext(t *testing.T) {
	spanContext := outgoingTestSpanContext(t)
	ctx := trace.ContextWithSpanContext(context.Background(), spanContext)
	ctx = transport.WithRequestID(ctx, "req-outgoing")
	ctx = transport.WithTraceID(ctx, "opaque-outgoing-trace")
	original := metadata.Pairs("custom", "value", "traceparent", "stale")
	ctx = metadata.NewOutgoingContext(ctx, original)
	request := &struct{ Query, Token string }{Query: "query-secret", Token: "token-secret"}
	called := false
	err := OutgoingMetadataInterceptor(transport.AuthModeInsecureDev)(
		ctx,
		"/test.Service/Method",
		request,
		nil,
		nil,
		func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			called = true
			md, ok := metadata.FromOutgoingContext(ctx)
			if !ok {
				t.Fatal("outgoing metadata is missing")
			}
			assertOutgoingMetadataValue(t, md, "x-request-id", "req-outgoing")
			assertOutgoingMetadataValue(t, md, "x-trace-id", "opaque-outgoing-trace")
			assertOutgoingMetadataValue(t, md, "traceparent", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
			assertOutgoingMetadataValue(t, md, transport.ServiceIdentityMetadata, transport.ServiceQAQD)
			assertOutgoingMetadataValue(t, md, "custom", "value")
			for key, values := range md {
				for _, value := range values {
					if strings.Contains(value, "query-secret") || strings.Contains(value, "token-secret") {
						t.Fatalf("sensitive metadata %s=%q", key, value)
					}
				}
			}
			return nil
		},
	)
	if err != nil || !called {
		t.Fatalf("interceptor called=%v error=%v", called, err)
	}
	if got := original.Get("traceparent"); len(got) != 1 || got[0] != "stale" {
		t.Fatalf("original metadata was mutated: %v", original)
	}
}

func TestOutgoingMetadataInterceptorWithoutValidSpanOmitsTraceParent(t *testing.T) {
	ctx := transport.WithRequestID(context.Background(), "req-no-span")
	ctx = transport.WithTraceID(ctx, "trace-no-span")
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs("custom", "value"))
	err := OutgoingMetadataInterceptor(transport.AuthModeMTLS)(
		ctx,
		"/test.Service/Method",
		nil,
		nil,
		nil,
		func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			md, ok := metadata.FromOutgoingContext(ctx)
			if !ok {
				t.Fatal("outgoing metadata is missing")
			}
			assertOutgoingMetadataValue(t, md, "x-request-id", "req-no-span")
			assertOutgoingMetadataValue(t, md, "x-trace-id", "trace-no-span")
			assertOutgoingMetadataValue(t, md, "custom", "value")
			if got := md.Get("traceparent"); len(got) != 0 {
				t.Fatalf("unexpected traceparent metadata = %v", got)
			}
			if got := md.Get(transport.ServiceIdentityMetadata); len(got) != 0 {
				t.Fatalf("unexpected service identity metadata = %v", got)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestOutgoingMetadataInterceptorNilContext(t *testing.T) {
	called := false
	err := OutgoingMetadataInterceptor(transport.AuthModeInsecureDev)(nil, "/test.Service/Method", nil, nil, nil,
		func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			called = true
			if ctx == nil {
				t.Fatal("invoker received nil context")
			}
			md, ok := metadata.FromOutgoingContext(ctx)
			if !ok {
				t.Fatal("outgoing metadata is missing")
			}
			if got := md.Get("traceparent"); len(got) != 0 {
				t.Fatalf("unexpected traceparent metadata = %v", got)
			}
			assertOutgoingMetadataValue(t, md, transport.ServiceIdentityMetadata, transport.ServiceQAQD)
			return nil
		})
	if err != nil || !called {
		t.Fatalf("interceptor called=%v error=%v", called, err)
	}
}

func outgoingTestSpanContext(t *testing.T) trace.SpanContext {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
}

func assertOutgoingMetadataValue(t *testing.T, md metadata.MD, key, want string) {
	t.Helper()
	if got := md.Get(key); len(got) != 1 || got[0] != want {
		t.Fatalf("metadata %s = %v, want %q", key, got, want)
	}
}
