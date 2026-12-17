package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const (
	testTraceID       = "0123456789abcdef0123456789abcdef"
	testSpanID        = "0123456789abcdef"
	testTraceParent   = "00-" + testTraceID + "-" + testSpanID + "-01"
	testTraceParent00 = "00-" + testTraceID + "-" + testSpanID + "-00"
)

func TestRequestContextMiddlewareExtractsRemoteSpanContext(t *testing.T) {
	var spanContext trace.SpanContext
	handler := RequestContextMiddleware(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		spanContext = trace.SpanContextFromContext(request.Context())
		if got := RequestIDFromContext(request.Context()); got != "req-http" {
			t.Fatalf("request ID = %q", got)
		}
		if got := TraceIDFromContext(request.Context()); got != "opaque-trace" {
			t.Fatalf("trace ID = %q", got)
		}
		if got := TraceParentFromContext(request.Context()); got != testTraceParent {
			t.Fatalf("traceparent = %q", got)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/v1/search?query=query-secret", nil)
	request.Header.Set(RequestIDHeader, "req-http")
	request.Header.Set(TraceIDHeader, "opaque-trace")
	request.Header.Set("traceparent", testTraceParent)
	request.Header.Set("tracestate", "vendor=value")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !spanContext.IsValid() || !spanContext.IsRemote() {
		t.Fatalf("span context = %+v, want valid remote context", spanContext)
	}
	if spanContext.TraceID().String() != testTraceID || spanContext.SpanID().String() != testSpanID {
		t.Fatalf("span context IDs = %s/%s", spanContext.TraceID(), spanContext.SpanID())
	}
	if !spanContext.IsSampled() || spanContext.TraceState().String() != "vendor=value" {
		t.Fatalf("span context flags/state = %v/%q", spanContext.TraceFlags(), spanContext.TraceState())
	}
	if recorder.Header().Get(RequestIDHeader) != "req-http" || recorder.Header().Get(TraceIDHeader) != "opaque-trace" {
		t.Fatalf("response correlation headers = %+v", recorder.Header())
	}
}

func TestRequestContextMiddlewareInvalidTraceParentFallback(t *testing.T) {
	tests := []struct {
		name        string
		traceParent string
		wantTraceID string
	}{
		{name: "absent"},
		{name: "malformed", traceParent: "not-a-traceparent"},
		{
			name:        "invalid span ID retains legacy trace ID fallback",
			traceParent: "00-" + testTraceID + "-0000000000000000-01",
			wantTraceID: testTraceID,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requestID, traceID string
			var spanContext trace.SpanContext
			handler := RequestContextMiddleware(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requestID = RequestIDFromContext(request.Context())
				traceID = TraceIDFromContext(request.Context())
				spanContext = trace.SpanContextFromContext(request.Context())
				writer.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.traceParent != "" {
				request.Header.Set("traceparent", test.traceParent)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)

			if requestID == "" || traceID == "" {
				t.Fatalf("generated correlation IDs = %q/%q", requestID, traceID)
			}
			if test.wantTraceID != "" && traceID != test.wantTraceID {
				t.Fatalf("trace ID = %q, want %q", traceID, test.wantTraceID)
			}
			if spanContext.IsValid() {
				t.Fatalf("invalid traceparent produced span context %+v", spanContext)
			}
			if recorder.Header().Get(RequestIDHeader) != requestID || recorder.Header().Get(TraceIDHeader) != traceID {
				t.Fatalf("response headers = %+v, context IDs = %q/%q", recorder.Header(), requestID, traceID)
			}
		})
	}
}

func TestGRPCServerExtractsRemoteSpanContext(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		ServiceIdentityMetadata, ServiceQAQD,
		requestIDMetadata, "req-grpc",
		traceIDMetadata, "opaque-grpc-trace",
		"traceparent", testTraceParent,
		"tracestate", "vendor=value",
	))
	var requestID, traceID, serviceIdentity string
	var spanContext trace.SpanContext
	_, err := UnaryServerInterceptor(IdentityConfig{Environment: "dev", AuthMode: AuthModeInsecureDev})(
		ctx,
		nil,
		&grpc.UnaryServerInfo{},
		func(ctx context.Context, request any) (any, error) {
			requestID = RequestIDFromContext(ctx)
			traceID = TraceIDFromContext(ctx)
			serviceIdentity, _ = ServiceIdentityFromContext(ctx)
			spanContext = trace.SpanContextFromContext(ctx)
			return nil, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if requestID != "req-grpc" || traceID != "opaque-grpc-trace" || serviceIdentity != ServiceQAQD {
		t.Fatalf("correlation/identity = %q/%q/%q", requestID, traceID, serviceIdentity)
	}
	if !spanContext.IsValid() || !spanContext.IsRemote() {
		t.Fatalf("span context = %+v, want valid remote context", spanContext)
	}
	if spanContext.TraceID().String() != testTraceID || spanContext.SpanID().String() != testSpanID {
		t.Fatalf("span context IDs = %s/%s", spanContext.TraceID(), spanContext.SpanID())
	}
	if !spanContext.IsSampled() || spanContext.TraceState().String() != "vendor=value" {
		t.Fatalf("span context flags/state = %v/%q", spanContext.TraceFlags(), spanContext.TraceState())
	}
}

func TestGRPCRequestContextInvalidTraceParentFallback(t *testing.T) {
	tests := []struct {
		name        string
		traceParent string
		wantTraceID string
	}{
		{name: "absent"},
		{name: "malformed", traceParent: "not-a-traceparent"},
		{
			name:        "invalid span ID retains legacy trace ID fallback",
			traceParent: "00-" + testTraceID + "-0000000000000000-01",
			wantTraceID: testTraceID,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			md := metadata.Pairs(requestIDMetadata, "req-grpc-fallback")
			if test.traceParent != "" {
				md.Set("traceparent", test.traceParent)
			}
			ctx := grpcRequestContext(metadata.NewIncomingContext(context.Background(), md))
			if got := RequestIDFromContext(ctx); got != "req-grpc-fallback" {
				t.Fatalf("request ID = %q", got)
			}
			traceID := TraceIDFromContext(ctx)
			if traceID == "" {
				t.Fatal("trace ID was not generated")
			}
			if test.wantTraceID != "" && traceID != test.wantTraceID {
				t.Fatalf("trace ID = %q, want %q", traceID, test.wantTraceID)
			}
			if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
				t.Fatalf("invalid traceparent produced span context %+v", spanContext)
			}
		})
	}
}

func TestTraceParentFromContext(t *testing.T) {
	if got := TraceParentFromContext(nil); got != "" {
		t.Fatalf("nil context traceparent = %q", got)
	}
	if got := TraceParentFromContext(context.Background()); got != "" {
		t.Fatalf("spanless context traceparent = %q", got)
	}
	spanContext := newTestSpanContext(t, trace.FlagsSampled)
	ctx := trace.ContextWithSpanContext(context.Background(), spanContext)
	if got := TraceParentFromContext(ctx); got != testTraceParent {
		t.Fatalf("traceparent = %q, want %q", got, testTraceParent)
	}
	spanContext = newTestSpanContext(t, 0)
	ctx = trace.ContextWithSpanContext(context.Background(), spanContext)
	if got := TraceParentFromContext(ctx); got != testTraceParent00 {
		t.Fatalf("unsampled traceparent = %q, want %q", got, testTraceParent00)
	}
}

func TestTraceContextUnaryClientInterceptorInjectsTraceParent(t *testing.T) {
	spanContext := newTestSpanContext(t, trace.FlagsSampled)
	ctx := trace.ContextWithSpanContext(context.Background(), spanContext)
	original := metadata.Pairs("x-request-id", "req-client", "custom", "value", "traceparent", "stale")
	ctx = metadata.NewOutgoingContext(ctx, original)
	request := &struct{ Query, Token string }{Query: "query-secret", Token: "token-secret"}
	called := false
	err := TraceContextUnaryClientInterceptor()(
		ctx,
		"/test.Service/Method",
		request,
		nil,
		nil,
		func(ctx context.Context, method string, gotRequest, gotResponse any, connection *grpc.ClientConn, options ...grpc.CallOption) error {
			called = true
			if method != "/test.Service/Method" || gotRequest != request || gotResponse != nil || connection != nil || len(options) != 1 {
				t.Fatalf("invoker arguments = %q/%p/%v/%v/%d", method, gotRequest, gotResponse, connection, len(options))
			}
			md, ok := metadata.FromOutgoingContext(ctx)
			if !ok {
				t.Fatal("outgoing metadata is missing")
			}
			if got := md.Get("traceparent"); len(got) != 1 || got[0] != testTraceParent {
				t.Fatalf("traceparent metadata = %v", got)
			}
			if got := md.Get("x-request-id"); len(got) != 1 || got[0] != "req-client" {
				t.Fatalf("request ID metadata = %v", got)
			}
			if got := md.Get("custom"); len(got) != 1 || got[0] != "value" {
				t.Fatalf("custom metadata = %v", got)
			}
			assertNoSensitiveMetadata(t, md)
			return nil
		},
		grpc.WaitForReady(true),
	)
	if err != nil || !called {
		t.Fatalf("interceptor called=%v error=%v", called, err)
	}
	if got := original.Get("traceparent"); len(got) != 1 || got[0] != "stale" {
		t.Fatalf("original metadata was mutated: %v", original)
	}
}

func TestTraceContextUnaryClientInterceptorWithoutValidSpanIsNoOp(t *testing.T) {
	t.Run("nil context", func(t *testing.T) {
		called := false
		err := TraceContextUnaryClientInterceptor()(nil, "/test.Service/Method", nil, nil, nil,
			func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
				called = true
				if ctx == nil {
					t.Fatal("invoker received nil context")
				}
				if md, ok := metadata.FromOutgoingContext(ctx); ok {
					t.Fatalf("unexpected outgoing metadata: %v", md)
				}
				return nil
			})
		if err != nil || !called {
			t.Fatalf("interceptor called=%v error=%v", called, err)
		}
	})

	t.Run("invalid span preserves metadata", func(t *testing.T) {
		ctx := trace.ContextWithSpanContext(context.Background(), trace.SpanContext{})
		ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs("custom", "value", "traceparent", "existing"))
		err := TraceContextUnaryClientInterceptor()(ctx, "/test.Service/Method", nil, nil, nil,
			func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
				md, ok := metadata.FromOutgoingContext(ctx)
				if !ok {
					t.Fatal("outgoing metadata is missing")
				}
				if got := md.Get("traceparent"); len(got) != 1 || got[0] != "existing" {
					t.Fatalf("traceparent metadata = %v", got)
				}
				if got := md.Get("custom"); len(got) != 1 || got[0] != "value" {
					t.Fatalf("custom metadata = %v", got)
				}
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func newTestSpanContext(t *testing.T, flags trace.TraceFlags) trace.SpanContext {
	t.Helper()
	traceID, err := trace.TraceIDFromHex(testTraceID)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex(testSpanID)
	if err != nil {
		t.Fatal(err)
	}
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: flags,
	})
}

func assertNoSensitiveMetadata(t *testing.T, md metadata.MD) {
	t.Helper()
	for key, values := range md {
		for _, value := range values {
			if strings.Contains(value, "query-secret") || strings.Contains(value, "token-secret") {
				t.Fatalf("sensitive metadata %s=%q", key, value)
			}
		}
	}
}
