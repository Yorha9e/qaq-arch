package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const ctlIdentity = "qaqctl"

func dialQAQ(endpoint string, deployment *config.Config, options globalOptions) (*grpc.ClientConn, error) {
	if strings.TrimSpace(endpoint) == "" {
		return nil, fmt.Errorf("gRPC endpoint is required")
	}
	caFile := options.caFile
	if caFile == "" {
		caFile = deployment.TLS.CAFile
	}
	certFile := options.certFile
	if certFile == "" {
		certFile = deployment.TLS.QaqdCertFile
	}
	keyFile := options.keyFile
	if keyFile == "" {
		keyFile = deployment.TLS.QaqdKeyFile
	}
	serverName := options.serverName
	if serverName == "" {
		serverName = deployment.TLS.ServerName
	}
	clientOptions, err := transport.NewClientOptions(transport.GRPCConfig{
		Environment:   deployment.Deployment.Environment,
		AuthMode:      deployment.Auth.Mode,
		Endpoint:      endpoint,
		CAFile:        caFile,
		CertFile:      certFile,
		KeyFile:       keyFile,
		ServerName:    serverName,
		DevWarning:    deployment.Auth.DevWarning,
		WarningWriter: io.Discard,
	}, transport.ErrorUnaryClientInterceptor())
	if err != nil {
		return nil, fmt.Errorf("configure gRPC client: %w", err)
	}
	connection, err := grpc.NewClient(endpoint, clientOptions...)
	if err != nil {
		return nil, fmt.Errorf("create gRPC client: %w", err)
	}
	return connection, nil
}

func rpcContext(ctx context.Context, deployment *config.Config, tenantID, requestID, traceID string) (context.Context, *commonv1.RequestContext) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		requestID = newID()
	}
	traceID = strings.TrimSpace(traceID)
	if traceID == "" {
		traceID = newID()
	}
	values := metadata.Pairs("x-request-id", requestID, "x-trace-id", traceID)
	if deployment.Auth.Mode == transport.AuthModeInsecureDev {
		values.Set(transport.ServiceIdentityMetadata, ctlIdentity)
	}
	ctx = metadata.NewOutgoingContext(ctx, values)
	ctx = transport.WithTraceID(ctx, traceID)
	ctx = transport.WithRequestID(ctx, requestID)
	return ctx, &commonv1.RequestContext{
		TenantId:               tenantID,
		ActorOrServiceIdentity: ctlIdentity,
		RequestId:              requestID,
		TraceId:                traceID,
		SchemaVersion:          schemaVersion,
	}
}

func requireAdminTransport(deployment *config.Config, options globalOptions) error {
	if deployment.Auth.Mode == transport.AuthModeInsecureDev {
		return nil
	}
	if options.certFile == "" || options.keyFile == "" {
		return fmt.Errorf("certificate authentication requires --cert and --key for admin operations")
	}
	certificate, err := tls.LoadX509KeyPair(options.certFile, options.keyFile)
	if err != nil {
		return fmt.Errorf("load admin client certificate: %w", err)
	}
	if len(certificate.Certificate) == 0 {
		return fmt.Errorf("admin client certificate is empty")
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return fmt.Errorf("parse admin client certificate: %w", err)
	}
	identity := certificateIdentity(leaf)
	if identity != ctlIdentity {
		return fmt.Errorf("admin operations require service identity %q, got %q", ctlIdentity, identity)
	}
	return nil
}

func certificateIdentity(certificate *x509.Certificate) string {
	if certificate == nil {
		return ""
	}
	if identity := strings.TrimSpace(certificate.Subject.CommonName); identity != "" {
		return identity
	}
	for _, uri := range certificate.URIs {
		if uri != nil && strings.TrimSpace(uri.String()) != "" {
			return uri.String()
		}
	}
	if len(certificate.DNSNames) > 0 {
		return certificate.DNSNames[0]
	}
	return ""
}

func marshalProto(message proto.Message) (json.RawMessage, error) {
	data, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("encode protobuf response: %w", err)
	}
	return json.RawMessage(data), nil
}

func newID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err == nil {
		return hex.EncodeToString(value[:])
	}
	return fmt.Sprintf("qaqctl-%d", time.Now().UnixNano())
}
