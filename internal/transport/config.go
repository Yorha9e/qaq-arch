package transport

import (
	"fmt"

	"github.com/Yorha9e/qaq-arch/internal/config"
)

const (
	ServiceQAQD      = "qaqd"
	ServiceQAQWorker = "qaq-worker"
	ServiceQAQIndex  = "qaq-index"
)

// GRPCConfigFromConfig projects the deployment configuration onto the gRPC
// transport settings for one service. endpoint is the listen address for a
// server or the dial target for a client.
func GRPCConfigFromConfig(deployment *config.Config, service, endpoint string) (GRPCConfig, error) {
	if deployment == nil {
		return GRPCConfig{}, fmt.Errorf("transport: deployment configuration is nil")
	}
	transportConfig := GRPCConfig{
		Environment: deployment.Deployment.Environment,
		AuthMode:    deployment.Auth.Mode,
		Endpoint:    endpoint,
		CAFile:      deployment.TLS.CAFile,
		ServerName:  deployment.TLS.ServerName,
		DevWarning:  deployment.Auth.DevWarning,
	}
	switch service {
	case ServiceQAQD:
		transportConfig.CertFile = deployment.TLS.QaqdCertFile
		transportConfig.KeyFile = deployment.TLS.QaqdKeyFile
	case ServiceQAQWorker:
		transportConfig.CertFile = deployment.TLS.QaqWorkerCertFile
		transportConfig.KeyFile = deployment.TLS.QaqWorkerKeyFile
	case ServiceQAQIndex:
		transportConfig.CertFile = deployment.TLS.QaqIndexCertFile
		transportConfig.KeyFile = deployment.TLS.QaqIndexKeyFile
	default:
		return GRPCConfig{}, fmt.Errorf("transport: unknown service %q", service)
	}
	return transportConfig, nil
}
