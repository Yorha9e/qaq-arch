package transport

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	// AuthModeMTLS requires verified certificates on both sides of gRPC.
	AuthModeMTLS = "mtls"
	// AuthModeLocalCert is the development certificate mode. It still uses
	// mutually verified TLS; staging and production reject it.
	AuthModeLocalCert = "local_cert"
	// AuthModeInsecureDev disables gRPC TLS and is restricted to loopback dev.
	AuthModeInsecureDev = "insecure_dev"
)

const defaultDevWarning = "insecure_dev disables gRPC transport authentication and is allowed only on loopback in dev"

// UploadFile uses a unary bytes field; leave headroom above the 32 MiB file cap.
const maxGRPCMessageSize = 40 << 20

// GRPCConfig configures one gRPC listener or outbound connection. Endpoint is
// the listen address for NewServerOptions and the dial target for
// NewClientOptions.
type GRPCConfig struct {
	Environment string
	AuthMode    string
	Endpoint    string

	CAFile     string
	CertFile   string
	KeyFile    string
	ServerName string

	DevWarning    string
	WarningWriter io.Writer
}

// NewServerOptions builds gRPC server options for the configured auth mode.
// Optional interceptors are chained in the supplied order.
func NewServerOptions(config GRPCConfig, interceptors ...grpc.UnaryServerInterceptor) ([]grpc.ServerOption, error) {
	credentials, err := serverCredentials(config)
	if err != nil {
		return nil, err
	}
	options := []grpc.ServerOption{
		grpc.Creds(credentials),
		grpc.MaxRecvMsgSize(maxGRPCMessageSize),
		grpc.MaxSendMsgSize(maxGRPCMessageSize),
	}
	if len(interceptors) > 0 {
		options = append(options, grpc.ChainUnaryInterceptor(interceptors...))
	}
	return options, nil
}

// ServerOptions is an alias for NewServerOptions.
func ServerOptions(config GRPCConfig, interceptors ...grpc.UnaryServerInterceptor) ([]grpc.ServerOption, error) {
	return NewServerOptions(config, interceptors...)
}

// NewClientOptions builds gRPC dial options for the configured auth mode.
// Optional interceptors are chained in the supplied order.
func NewClientOptions(config GRPCConfig, interceptors ...grpc.UnaryClientInterceptor) ([]grpc.DialOption, error) {
	credentials, err := clientCredentials(config)
	if err != nil {
		return nil, err
	}
	options := []grpc.DialOption{
		grpc.WithTransportCredentials(credentials),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxGRPCMessageSize), grpc.MaxCallSendMsgSize(maxGRPCMessageSize)),
	}
	if len(interceptors) > 0 {
		options = append(options, grpc.WithChainUnaryInterceptor(interceptors...))
	}
	return options, nil
}

// ClientOptions is an alias for NewClientOptions.
func ClientOptions(config GRPCConfig, interceptors ...grpc.UnaryClientInterceptor) ([]grpc.DialOption, error) {
	return NewClientOptions(config, interceptors...)
}

func serverCredentials(config GRPCConfig) (credentials.TransportCredentials, error) {
	if err := validateGRPCConfig(config); err != nil {
		return nil, err
	}
	if config.AuthMode == AuthModeInsecureDev {
		warnInsecureDev(config)
		return insecure.NewCredentials(), nil
	}
	tlsConfig, err := buildTLSConfig(config, true)
	if err != nil {
		return nil, err
	}
	return credentials.NewTLS(tlsConfig), nil
}

func clientCredentials(config GRPCConfig) (credentials.TransportCredentials, error) {
	if err := validateGRPCConfig(config); err != nil {
		return nil, err
	}
	if config.AuthMode == AuthModeInsecureDev {
		warnInsecureDev(config)
		return insecure.NewCredentials(), nil
	}
	tlsConfig, err := buildTLSConfig(config, false)
	if err != nil {
		return nil, err
	}
	return credentials.NewTLS(tlsConfig), nil
}

func validateGRPCConfig(config GRPCConfig) error {
	switch config.Environment {
	case "dev", "staging", "production":
	default:
		return fmt.Errorf("transport: environment must be dev, staging, or production")
	}

	switch config.AuthMode {
	case AuthModeInsecureDev, AuthModeLocalCert, AuthModeMTLS:
	default:
		return fmt.Errorf("transport: auth mode must be mtls, local_cert, or insecure_dev")
	}

	if (config.Environment == "staging" || config.Environment == "production") && config.AuthMode != AuthModeMTLS {
		return fmt.Errorf("transport: staging and production require mtls")
	}
	if config.AuthMode == AuthModeInsecureDev {
		if config.Environment != "dev" {
			return fmt.Errorf("transport: insecure_dev is only allowed in dev")
		}
		if !isLoopbackEndpoint(config.Endpoint) {
			return fmt.Errorf("transport: insecure_dev requires a loopback endpoint")
		}
		return nil
	}
	if strings.TrimSpace(config.CAFile) == "" {
		return fmt.Errorf("transport: CA file is required for certificate authentication")
	}
	if strings.TrimSpace(config.CertFile) == "" {
		return fmt.Errorf("transport: certificate file is required for certificate authentication")
	}
	if strings.TrimSpace(config.KeyFile) == "" {
		return fmt.Errorf("transport: key file is required for certificate authentication")
	}
	return nil
}

func buildTLSConfig(config GRPCConfig, server bool) (*tls.Config, error) {
	caPEM, err := os.ReadFile(config.CAFile)
	if err != nil {
		return nil, fmt.Errorf("transport: read CA file: %w", err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("transport: CA file contains no certificates")
	}
	certificate, err := tls.LoadX509KeyPair(config.CertFile, config.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("transport: load certificate: %w", err)
	}

	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS12,
	}
	if server {
		tlsConfig.ClientCAs = caPool
		tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
	} else {
		tlsConfig.RootCAs = caPool
		tlsConfig.ServerName = config.ServerName
	}
	return tlsConfig, nil
}

func warnInsecureDev(config GRPCConfig) {
	writer := config.WarningWriter
	if writer == nil {
		writer = os.Stderr
	}
	warning := strings.TrimSpace(config.DevWarning)
	if warning == "" {
		warning = defaultDevWarning
	}
	_, _ = fmt.Fprintf(writer, "WARNING: %s (environment=%s endpoint=%s)\n", warning, config.Environment, config.Endpoint)
}

func isLoopbackEndpoint(endpoint string) bool {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return false
	}
	if strings.Contains(endpoint, "://") {
		parsed, err := url.Parse(endpoint)
		return err == nil && isLoopbackHost(parsed.Hostname())
	}
	host, _, err := net.SplitHostPort(endpoint)
	return err == nil && isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
