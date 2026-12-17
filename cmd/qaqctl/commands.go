package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/contractaudit"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

type configValidateResponse struct {
	SchemaVersion string `json:"schema_version"`
	OK            bool   `json:"ok"`
	ConfigPath    string `json:"config_path"`
	Environment   string `json:"environment"`
	AuthMode      string `json:"auth_mode"`
}

type contractAuditResponse struct {
	SchemaVersion string `json:"schema_version"`
	OK            bool   `json:"ok"`
	Root          string `json:"root"`
}

type doctorCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

type doctorResponse struct {
	SchemaVersion string        `json:"schema_version"`
	OK            bool          `json:"ok"`
	Checks        []doctorCheck `json:"checks"`
}

type verifyChainResponse struct {
	SchemaVersion string `json:"schema_version"`
	OK            bool   `json:"ok"`
	Tenant        string `json:"tenant"`
	Verified      bool   `json:"verified"`
}

func execute(args []string) (any, error) {
	options, command, err := parseArgs(args)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), options.timeout)
	defer cancel()

	if len(command) == 0 {
		return nil, badRequest("command is required")
	}
	switch command[0] {
	case "backup":
		if len(command) < 2 {
			return nil, badRequest("usage: qaqctl backup create|verify|restore")
		}
		switch command[1] {
		case "create":
			return runBackupCreate(ctx, options, command[2:])
		case "verify":
			return runBackupVerify(ctx, options, command[2:])
		case "restore":
			return runBackupRestore(ctx, options, command[2:])
		default:
			return nil, badRequest("unknown backup command %q", command[1])
		}
	case "config":
		if len(command) < 2 {
			return nil, badRequest("usage: qaqctl config validate|reload")
		}
		switch command[1] {
		case "validate":
			if len(command) != 2 {
				return nil, badRequest("usage: qaqctl config validate")
			}
			return runConfigValidate(options.configPath)
		case "reload":
			return runConfigReload(ctx, options, command[2:])
		default:
			return nil, badRequest("unknown config command %q", command[1])
		}
	case "contract":
		if len(command) < 2 || command[1] != "audit" {
			return nil, badRequest("usage: qaqctl contract audit [--root PATH]")
		}
		return runContractAudit(command[2:])
	case "doctor":
		if len(command) != 1 {
			return nil, badRequest("usage: qaqctl doctor")
		}
		return runDoctor(ctx, options.configPath)
	case "job":
		if len(command) < 2 {
			return nil, badRequest("usage: qaqctl job get|retry")
		}
		switch command[1] {
		case "get":
			return runJobGet(ctx, options, command[2:])
		case "retry":
			return runJobRetry(ctx, options, command[2:])
		default:
			return nil, badRequest("unknown job command %q", command[1])
		}
	case "knowledge-profile":
		if len(command) < 2 {
			return nil, badRequest("usage: qaqctl knowledge-profile validate|list|status|reload")
		}
		switch command[1] {
		case "validate":
			return runKnowledgeProfileValidate(ctx, options, command[2:])
		case "list":
			return runKnowledgeProfileList(ctx, options, command[2:])
		case "status":
			return runKnowledgeProfileStatus(ctx, options, command[2:])
		case "reload":
			return runKnowledgeProfileReload(ctx, options, command[2:])
		default:
			return nil, badRequest("unknown knowledge-profile command %q", command[1])
		}
	case "migration":
		if len(command) < 2 {
			return nil, badRequest("usage: qaqctl migration expand|backfill|verify|status|switch|rollback|clear|contract-plan")
		}
		switch command[1] {
		case "switch":
			return runMigrationModeSwitch(options.configPath, command[2:])
		case "rollback":
			return runMigrationModeRollback(options.configPath, command[2:])
		case "clear":
			return runMigrationModeClear(options.configPath, command[2:])
		case "contract-plan":
			return runMigrationContractPlan(options.configPath, command[2:])
		default:
			return runMigration(ctx, command[1:])
		}
	case "verify-chain":
		return runVerifyChain(ctx, options, command[1:])
	case "snapshot":
		if len(command) < 2 {
			return nil, badRequest("usage: qaqctl snapshot status|rollback")
		}
		switch command[1] {
		case "status":
			return runSnapshotStatus(ctx, options, command[2:])
		case "rollback":
			return runSnapshotRollback(ctx, options, command[2:])
		default:
			return nil, badRequest("unknown snapshot command %q", command[1])
		}
	default:
		return nil, badRequest("unknown command %q", command[0])
	}
}

func runConfigValidate(path string) (configValidateResponse, error) {
	deployment, err := loadValidatedConfig(path)
	if err != nil {
		return configValidateResponse{}, err
	}
	return configValidateResponse{
		SchemaVersion: schemaVersion,
		OK:            true,
		ConfigPath:    path,
		Environment:   deployment.Deployment.Environment,
		AuthMode:      deployment.Auth.Mode,
	}, nil
}

func runContractAudit(args []string) (contractAuditResponse, error) {
	root := "."
	flags := newFlagSet("contract audit")
	flags.StringVar(&root, "root", root, "repository root to audit")
	if err := flags.Parse(args); err != nil {
		return contractAuditResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return contractAuditResponse{}, badRequest("%v", err)
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return contractAuditResponse{}, internalError("resolve audit root: %v", err)
	}
	if err := contractaudit.Run(absoluteRoot); err != nil {
		return contractAuditResponse{}, internalError("%v", err)
	}
	return contractAuditResponse{SchemaVersion: schemaVersion, OK: true, Root: absoluteRoot}, nil
}

func runDoctor(ctx context.Context, configPath string) (doctorResponse, error) {
	report := doctorResponse{SchemaVersion: schemaVersion, OK: true}
	deployment, err := loadValidatedConfig(configPath)
	if err != nil {
		report.OK = false
		report.Checks = append(report.Checks, doctorCheck{Name: "config", Passed: false, Detail: err.Error()})
		return report, apierr.New(apierr.CodeValidationFailed, "doctor failed").WithDetail("checks", report.Checks)
	}
	report.Checks = append(report.Checks, doctorCheck{Name: "config", Passed: true, Detail: configPath})

	if _, err := loadConfiguredKnowledgeProfiles(ctx, deployment); err != nil {
		report.OK = false
		report.Checks = append(report.Checks, doctorCheck{Name: "knowledge_profile", Passed: false, Detail: err.Error()})
	} else {
		report.Checks = append(report.Checks, doctorCheck{Name: "knowledge_profile", Passed: true, Detail: deployment.KnowledgeProfile.ProfileDir})
	}

	if deployment.Auth.Mode == "local_cert" || deployment.Auth.Mode == "mtls" {
		if err := checkTLSMaterial(deployment.TLS); err != nil {
			report.OK = false
			report.Checks = append(report.Checks, doctorCheck{Name: "tls_material", Passed: false, Detail: err.Error()})
		} else {
			report.Checks = append(report.Checks, doctorCheck{Name: "tls_material", Passed: true})
		}
	}

	database, err := store.OpenRO(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
	if err != nil {
		report.OK = false
		report.Checks = append(report.Checks, doctorCheck{Name: "sqlite_ro", Passed: false, Detail: err.Error()})
	} else {
		sqliteCheckIndex := len(report.Checks)
		report.Checks = append(report.Checks, doctorCheck{Name: "sqlite_ro", Passed: true})
		if err := store.VerifyChain(ctx, database, store.OpsTenantID); err != nil {
			report.OK = false
			report.Checks = append(report.Checks, doctorCheck{Name: "qaq_ops_chain", Passed: false, Detail: err.Error()})
		} else {
			report.Checks = append(report.Checks, doctorCheck{Name: "qaq_ops_chain", Passed: true, Detail: store.OpsTenantID})
		}
		if err := database.Close(); err != nil {
			report.OK = false
			report.Checks[sqliteCheckIndex].Passed = false
			report.Checks[sqliteCheckIndex].Detail = err.Error()
		}
	}

	for _, check := range []struct {
		name   string
		target string
	}{
		{name: "worker_tcp", target: deployment.Services.Qaqd.WorkerTarget},
		{name: "index_tcp", target: deployment.Services.Qaqd.IndexTarget},
	} {
		if err := checkTCP(ctx, check.target); err != nil {
			report.OK = false
			report.Checks = append(report.Checks, doctorCheck{Name: check.name, Passed: false, Detail: err.Error()})
			continue
		}
		report.Checks = append(report.Checks, doctorCheck{Name: check.name, Passed: true, Detail: check.target})
	}

	if !report.OK {
		return report, apierr.New(apierr.CodeInternal, "doctor failed").WithDetail("checks", report.Checks)
	}
	return report, nil
}

func checkTLSMaterial(tlsConfig config.TLSConfig) error {
	caPEM, err := os.ReadFile(tlsConfig.CAFile)
	if err != nil {
		return fmt.Errorf("read CA certificate: %w", err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return fmt.Errorf("parse CA certificate %s: no valid certificates", tlsConfig.CAFile)
	}
	now := time.Now()
	rest := caPEM
	for len(rest) > 0 {
		block, next := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = next
		if block.Type != "CERTIFICATE" {
			continue
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("parse CA certificate %s: %w", tlsConfig.CAFile, err)
		}
		if now.Before(certificate.NotBefore) || now.After(certificate.NotAfter) {
			return fmt.Errorf("CA certificate %s is outside its validity window", tlsConfig.CAFile)
		}
	}

	keyPairs := []struct {
		name     string
		certFile string
		keyFile  string
	}{
		{name: "qaqd", certFile: tlsConfig.QaqdCertFile, keyFile: tlsConfig.QaqdKeyFile},
		{name: "qaq-worker", certFile: tlsConfig.QaqWorkerCertFile, keyFile: tlsConfig.QaqWorkerKeyFile},
		{name: "qaq-index", certFile: tlsConfig.QaqIndexCertFile, keyFile: tlsConfig.QaqIndexKeyFile},
	}
	for _, keyPair := range keyPairs {
		material, err := tls.LoadX509KeyPair(keyPair.certFile, keyPair.keyFile)
		if err != nil {
			return fmt.Errorf("load %s certificate/key pair: %w", keyPair.name, err)
		}
		if len(material.Certificate) == 0 {
			return fmt.Errorf("load %s certificate/key pair: certificate is empty", keyPair.name)
		}
		leaf, err := x509.ParseCertificate(material.Certificate[0])
		if err != nil {
			return fmt.Errorf("parse %s leaf certificate: %w", keyPair.name, err)
		}
		if now.Before(leaf.NotBefore) {
			return fmt.Errorf("%s leaf certificate is not valid before %s", keyPair.name, leaf.NotBefore.UTC().Format(time.RFC3339))
		}
		if now.After(leaf.NotAfter) {
			return fmt.Errorf("%s leaf certificate expired at %s", keyPair.name, leaf.NotAfter.UTC().Format(time.RFC3339))
		}
		if _, err := leaf.Verify(x509.VerifyOptions{
			Roots:     caPool,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		}); err != nil {
			return fmt.Errorf("verify %s certificate chain: %w", keyPair.name, err)
		}
	}
	return nil
}

func checkTCP(ctx context.Context, target string) error {
	dialer := net.Dialer{Timeout: 2 * time.Second}
	connection, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return fmt.Errorf("dial %s: %w", target, err)
	}
	return connection.Close()
}

func runVerifyChain(ctx context.Context, options globalOptions, args []string) (verifyChainResponse, error) {
	tenantID := "internal"
	flags := newFlagSet("verify-chain")
	flags.StringVar(&tenantID, "tenant", tenantID, "tenant event chain to verify")
	if err := flags.Parse(args); err != nil {
		return verifyChainResponse{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return verifyChainResponse{}, badRequest("%v", err)
	}
	if strings.TrimSpace(tenantID) == "" {
		return verifyChainResponse{}, badRequest("tenant must not be empty")
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return verifyChainResponse{}, err
	}
	database, err := store.OpenRO(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
	if err != nil {
		return verifyChainResponse{}, internalError("open SQLite read-only: %v", err)
	}
	defer func() { _ = database.Close() }()
	if err := store.VerifyChain(ctx, database, tenantID); err != nil {
		return verifyChainResponse{}, apierr.New(apierr.CodeValidationFailed, "verify chain failed").
			WithDetail("tenant", tenantID).
			WithDetail("cause", err.Error())
	}
	return verifyChainResponse{SchemaVersion: schemaVersion, OK: true, Tenant: tenantID, Verified: true}, nil
}

func runJobGet(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	var request jobGetOptions
	flags := newFlagSet("job get")
	flags.StringVar(&request.jobID, "job-id", "", "job ID")
	flags.StringVar(&request.tenantID, "tenant", "internal", "tenant ID")
	flags.StringVar(&request.requestID, "request-id", "", "request ID")
	flags.StringVar(&request.traceID, "trace-id", "", "trace ID")
	if err := flags.Parse(args); err != nil {
		return nil, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return nil, badRequest("%v", err)
	}
	if strings.TrimSpace(request.jobID) == "" {
		return nil, badRequest("job-id is required")
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	connection, err := dialQAQ(deployment.Services.Qaqd.WorkerTarget, deployment, options)
	if err != nil {
		return nil, internalError("%v", err)
	}
	defer func() { _ = connection.Close() }()
	rpcCtx, requestContext := rpcContext(ctx, deployment, request.tenantID, request.requestID, request.traceID)
	response, err := workerv1.NewWorkerCommandClient(connection).GetJob(rpcCtx, &workerv1.GetJobRequest{
		Context:       requestContext,
		JobId:         request.jobID,
		SchemaVersion: schemaVersion,
	})
	if err != nil {
		return nil, err
	}
	if response == nil || response.GetJob() == nil {
		return nil, internalError("worker returned no job")
	}
	return marshalProto(response)
}

type jobGetOptions struct {
	jobID     string
	tenantID  string
	requestID string
	traceID   string
}

func runSnapshotStatus(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	request, err := parseSnapshotFlags("snapshot status", args, false)
	if err != nil {
		return nil, err
	}
	if err := requireAdminToken(options); err != nil {
		return nil, err
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	client, err := newAdminHTTPClient(options, deployment)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if request.tenantID != "" {
		query.Set("tenant", request.tenantID)
	}
	path := "/v1/admin/snapshot"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var response json.RawMessage
	if err := client.doJSON(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func runSnapshotRollback(ctx context.Context, options globalOptions, args []string) (json.RawMessage, error) {
	request, err := parseSnapshotFlags("snapshot rollback", args, true)
	if err != nil {
		return nil, err
	}
	if err := requireAdminToken(options); err != nil {
		return nil, err
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return nil, err
	}
	client, err := newAdminHTTPClient(options, deployment)
	if err != nil {
		return nil, err
	}
	body := struct {
		SchemaVersion string `json:"schema_version"`
		Context       struct {
			TenantID string `json:"tenant_id"`
		} `json:"context"`
		TargetIndexVersion         string  `json:"target_index_version"`
		ExpectedActiveIndexVersion *string `json:"expected_active_index_version,omitempty"`
		Reason                     string  `json:"reason,omitempty"`
	}{
		SchemaVersion:              schemaVersion,
		TargetIndexVersion:         request.indexVersion,
		ExpectedActiveIndexVersion: optionalString(request.expectedActiveIndexVersion),
		Reason:                     request.reason,
	}
	body.Context.TenantID = request.tenantID
	raw, err := client.doJSONRaw(ctx, http.MethodPost, "/v1/admin/snapshot/rollback", body)
	if err != nil {
		return nil, err
	}
	var job adminJobStatus
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, internalError("decode snapshot rollback job")
	}
	if job.JobID == "" {
		return nil, internalError("snapshot rollback response did not include job_id")
	}
	if !request.wait {
		return raw, nil
	}
	return waitForAdminJob(ctx, client, raw, job, request.tenantID)
}

type adminJobStatus struct {
	SchemaVersion string `json:"schema_version"`
	JobID         string `json:"job_id"`
	JobType       string `json:"job_type"`
	Status        string `json:"status"`
	Stage         string `json:"stage"`
	LastError     *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"last_error"`
}

func waitForAdminJob(ctx context.Context, client *adminHTTPClient, raw json.RawMessage, job adminJobStatus, tenantID string) (json.RawMessage, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		switch job.Status {
		case "succeeded":
			return raw, nil
		case "failed", "partial", "cancelled":
			return nil, apierr.New(apierr.CodeInternal, "snapshot rollback job did not succeed").
				WithDetail("job_id", job.JobID).
				WithDetail("status", job.Status).
				WithDetail("stage", job.Stage)
		}
		select {
		case <-ctx.Done():
			return nil, apierr.New(apierr.CodeRequestTimeout, "snapshot rollback wait timed out").WithDetail("job_id", job.JobID)
		case <-ticker.C:
		}
		path := "/v1/admin/jobs/" + url.PathEscape(job.JobID)
		if tenantID != "" {
			query := url.Values{}
			query.Set("tenant", tenantID)
			path += "?" + query.Encode()
		}
		currentRaw, err := client.doJSONRaw(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var current adminJobStatus
		if err := json.Unmarshal(currentRaw, &current); err != nil {
			return nil, internalError("decode admin job response")
		}
		if current.JobID == "" {
			return nil, internalError("admin job response did not include job_id")
		}
		raw = currentRaw
		job = current
	}
}

type snapshotOptions struct {
	tenantID                   string
	indexVersion               string
	expectedActiveIndexVersion string
	reason                     string
	wait                       bool
}

func parseSnapshotFlags(name string, args []string, rollback bool) (snapshotOptions, error) {
	var request snapshotOptions
	flags := newFlagSet(name)
	flags.StringVar(&request.tenantID, "tenant", "", "tenant ID (defaults to the authenticated admin tenant)")
	if rollback {
		flags.StringVar(&request.indexVersion, "index-version", "", "target index version")
		flags.StringVar(&request.expectedActiveIndexVersion, "expected-active-index-version", "", "optional active version precondition")
		flags.StringVar(&request.reason, "reason", "", "rollback reason")
		flags.BoolVar(&request.wait, "wait", false, "wait until the rollback job reaches a terminal state")
	}
	if err := flags.Parse(args); err != nil {
		return snapshotOptions{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return snapshotOptions{}, badRequest("%v", err)
	}
	if rollback && strings.TrimSpace(request.indexVersion) == "" {
		return snapshotOptions{}, badRequest("index-version is required")
	}
	return request, nil
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func loadValidatedConfig(path string) (*config.Config, error) {
	deployment, err := config.Load(path)
	if err != nil {
		return nil, apierr.New(apierr.CodeValidationFailed, err.Error())
	}
	if err := config.Validate(deployment); err != nil {
		return nil, apierr.New(apierr.CodeValidationFailed, err.Error())
	}
	return deployment, nil
}

func badRequest(format string, args ...any) error {
	return apierr.New(apierr.CodeBadRequest, fmt.Sprintf(format, args...))
}

func internalError(format string, args ...any) error {
	return apierr.New(apierr.CodeInternal, fmt.Sprintf(format, args...))
}
