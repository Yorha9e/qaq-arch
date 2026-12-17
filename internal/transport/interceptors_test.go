package transport

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

func TestMTLSServiceIdentityExtraction(t *testing.T) {
	certificate := &x509.Certificate{Subject: pkix.Name{CommonName: "qaq-worker"}}
	ctx := peer.NewContext(context.Background(), &peer.Peer{
		AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
			VerifiedChains: [][]*x509.Certificate{{certificate}},
		}},
	})
	interceptor := IdentityUnaryServerInterceptor(IdentityConfig{Environment: "dev", AuthMode: AuthModeMTLS})
	called := false
	_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, request any) (any, error) {
		called = true
		serviceIdentity, ok := ServiceIdentityFromContext(ctx)
		if !ok || serviceIdentity != "qaq-worker" {
			t.Fatalf("service identity = %q, %v", serviceIdentity, ok)
		}
		return "ok", nil
	})
	if err != nil || !called {
		t.Fatalf("interceptor called=%v error=%v", called, err)
	}
}

func TestMTLSIdentityRejectsUnverifiedPeerAndMetadataSpoofing(t *testing.T) {
	interceptor := IdentityUnaryServerInterceptor(IdentityConfig{Environment: "dev", AuthMode: AuthModeLocalCert})
	handler := func(ctx context.Context, request any) (any, error) {
		t.Fatal("handler was called without an verified mTLS peer")
		return nil, nil
	}

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(ServiceIdentityMetadata, "qaq-admin"))
	_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, handler)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("metadata-only identity error = %v, want unauthenticated", err)
	}

	ctx = peer.NewContext(context.Background(), &peer.Peer{
		AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
			PeerCertificates: []*x509.Certificate{{Subject: pkix.Name{CommonName: "qaq-worker"}}},
		}},
	})
	_, err = interceptor(ctx, nil, &grpc.UnaryServerInfo{}, handler)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unverified peer error = %v, want unauthenticated", err)
	}
}

func TestInsecureDevExplicitServiceIdentityMetadata(t *testing.T) {
	interceptor := IdentityUnaryServerInterceptor(IdentityConfig{Environment: "dev", AuthMode: AuthModeInsecureDev})
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(ServiceIdentityMetadata, "qaqd"))
	_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, request any) (any, error) {
		serviceIdentity, ok := ServiceIdentityFromContext(ctx)
		if !ok || serviceIdentity != "qaqd" {
			t.Fatalf("service identity = %q, %v", serviceIdentity, ok)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, metadataValues := range [][]string{nil, {"qaqd", "qaq-worker"}, {""}, {"bad identity"}} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{ServiceIdentityMetadata: metadataValues})
		_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) {
			t.Fatal("handler was called with invalid dev identity metadata")
			return nil, nil
		})
		if status.Code(err) != codes.Unauthenticated {
			t.Errorf("metadata %v error = %v, want unauthenticated", metadataValues, err)
		}
	}
}

func TestUnaryServerInterceptorMapsErrorsAndRequestID(t *testing.T) {
	interceptor := UnaryServerInterceptor(IdentityConfig{Environment: "dev", AuthMode: AuthModeInsecureDev})
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		ServiceIdentityMetadata, "qaqd",
		requestIDMetadata, "req-42",
	))
	_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, request any) (any, error) {
		if got := RequestIDFromContext(ctx); got != "req-42" {
			t.Fatalf("request ID = %q", got)
		}
		return nil, apierr.New(apierr.CodeVersionConflict, "stale").WithDetail("current_version", 3)
	})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("gRPC code = %v, want already exists", status.Code(err))
	}
	converted := FromGRPCStatus(status.Convert(err))
	var envelope *apierr.Error
	if !errors.As(converted, &envelope) {
		t.Fatalf("converted error = %T, want *apierr.Error", converted)
	}
	if envelope.Code != apierr.CodeVersionConflict || envelope.RequestID != "req-42" || envelope.Details["current_version"] != float64(3) {
		t.Fatalf("unexpected envelope: %+v", envelope)
	}
}
