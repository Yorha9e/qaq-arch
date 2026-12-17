// Package qaqd implements the minimal QAQ HTTP vertical slice.
package qaqd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	deploymentconfig "github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	// SchemaVersion is the HTTP/JSON contract version emitted by qaqd.
	SchemaVersion             = "1"
	defaultKnowledgeProfileID = "engineering_v1"
	maxRequestBody            = 16 << 20
)

var (
	identifierPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	fetchHandlePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)
	policyIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	profileIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	scopePattern       = regexp.MustCompile(`^(?:global|org:[A-Za-z0-9][A-Za-z0-9._:-]{0,127}|project:[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$`)
	sourceRefPattern   = regexp.MustCompile(`^[^#]+#[^#]*~[0-9]+$`)
	sha256Pattern      = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// IndexClient is the subset of qaq-index used by the HTTP adapter.
type IndexClient interface {
	Search(context.Context, *indexv1.SearchRequest, ...grpc.CallOption) (*indexv1.SearchResponse, error)
	FetchEvidence(context.Context, *indexv1.FetchEvidenceRequest, ...grpc.CallOption) (*indexv1.FetchEvidenceResponse, error)
	FetchDocument(context.Context, *indexv1.FetchDocumentRequest, ...grpc.CallOption) (*indexv1.FetchDocumentResponse, error)
	GetSnapshot(context.Context, *indexv1.GetSnapshotRequest, ...grpc.CallOption) (*indexv1.GetSnapshotResponse, error)
}

// WorkerClient is the subset of qaq-worker used by the HTTP adapter.
type WorkerClient interface {
	SubmitJob(context.Context, *workerv1.SubmitJobRequest, ...grpc.CallOption) (*workerv1.SubmitJobResponse, error)
	CreateUploadSession(context.Context, *workerv1.CreateUploadSessionRequest, ...grpc.CallOption) (*workerv1.CreateUploadSessionResponse, error)
	UploadFile(context.Context, *workerv1.UploadFileRequest, ...grpc.CallOption) (*workerv1.UploadFileResponse, error)
	CommitUpload(context.Context, *workerv1.CommitUploadRequest, ...grpc.CallOption) (*workerv1.CommitUploadResponse, error)
	GetUploadSession(context.Context, *workerv1.GetUploadSessionRequest, ...grpc.CallOption) (*workerv1.GetUploadSessionResponse, error)
	GetJob(context.Context, *workerv1.GetJobRequest, ...grpc.CallOption) (*workerv1.GetJobResponse, error)
	AdminGetJob(context.Context, *workerv1.GetJobRequest, ...grpc.CallOption) (*workerv1.GetJobResponse, error)
	CancelJob(context.Context, *workerv1.CancelJobRequest, ...grpc.CallOption) (*workerv1.CancelJobResponse, error)
	FindJobByIdempotencyKey(context.Context, *workerv1.FindJobByIdempotencyKeyRequest, ...grpc.CallOption) (*workerv1.FindJobByIdempotencyKeyResponse, error)
	RetryJob(context.Context, *workerv1.RetryJobRequest, ...grpc.CallOption) (*workerv1.RetryJobResponse, error)
	ListSnapshotManifests(context.Context, *workerv1.ListSnapshotManifestsRequest, ...grpc.CallOption) (*workerv1.ListSnapshotManifestsResponse, error)
	RecordOpsAudit(context.Context, *workerv1.RecordOpsAuditRequest, ...grpc.CallOption) (*workerv1.RecordOpsAuditResponse, error)
}

// PolicyLoader resolves compiled policy snapshots.
type PolicyLoader interface {
	Resolve(context.Context, string, string, string) (*policy.Snapshot, error)
}

// Config configures the qaqd HTTP adapter. Tokens and TokensJSON are convenient
// alternatives to supplying an Authenticator; Authenticator takes precedence.
type Config struct {
	Authenticator identity.Authenticator
	Tokens        []identity.Token
	TokensJSON    string
	Policy        PolicyLoader
	Profile       kprofile.Provider
	ProfileDir    string
	// DefaultProfileID is selected when a request omits knowledge_profile_id.
	// An empty value retains the engineering_v1 compatibility default.
	DefaultProfileID string
	Migration        migrationflag.Config
	Embedder         embed.Embedder
	Index            IndexClient
	Worker           WorkerClient
	Facts            *store.DB
	Telemetry        *observability.Telemetry
	Logger           *slog.Logger

	// Deployment and ConfigContent enable the admin configuration document API.
	// ConfigPath is required for persisted reloads.
	Deployment    *deploymentconfig.Config
	ConfigPath    string
	ConfigContent []byte

	// DisableLegacySync removes the one-release compatibility routes.
	DisableLegacySync bool
}

// Server owns the qaqd HTTP handler and its upstream adapters.
type Server struct {
	authenticator identity.Authenticator
	runtimeMu     sync.RWMutex
	policy        PolicyLoader
	profile       kprofile.Provider
	profileDir    string
	// DefaultProfileID remains exported for compatibility with existing callers.
	DefaultProfileID string
	profileReload    sync.Mutex
	migration        atomic.Value
	embedder         embed.Embedder
	index            IndexClient
	worker           WorkerClient
	facts            *store.DB
	telemetry        *observability.Telemetry
	logger           *slog.Logger
	handler          http.Handler
	disableLegacy    bool

	configPath    string
	activeConfig  *deploymentconfig.Config
	configContent []byte
	configHash    string
	reloadedAt    time.Time
}

// New validates the adapter configuration and builds the HTTP handler.
func New(config Config) (*Server, error) {
	if config.Profile == nil {
		return nil, fmt.Errorf("qaqd: knowledge profile provider is required")
	}
	if config.DefaultProfileID == "" {
		config.DefaultProfileID = defaultKnowledgeProfileID
	}
	if !profileIDPattern.MatchString(config.DefaultProfileID) {
		return nil, fmt.Errorf("qaqd: invalid default knowledge_profile_id")
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	authenticator := config.Authenticator
	if authenticator == nil {
		tokens := append([]identity.Token(nil), config.Tokens...)
		if strings.TrimSpace(config.TokensJSON) != "" {
			parsed, err := ParseTokensJSON([]byte(config.TokensJSON))
			if err != nil {
				return nil, err
			}
			tokens = parsed
		}
		authenticator = identity.NewStaticAuthenticator(tokens)
	}
	if config.Migration.DefaultMode == "" {
		config.Migration.DefaultMode = migrationflag.ModeLegacy
	}
	if err := config.Migration.Validate(); err != nil {
		return nil, err
	}
	server := &Server{
		authenticator:    authenticator,
		policy:           config.Policy,
		profile:          config.Profile,
		profileDir:       config.ProfileDir,
		DefaultProfileID: config.DefaultProfileID,
		embedder:         config.Embedder,
		index:            config.Index,
		worker:           config.Worker,
		facts:            config.Facts,
		telemetry:        config.Telemetry,
		logger:           logger,
		disableLegacy:    config.DisableLegacySync,
		configPath:       strings.TrimSpace(config.ConfigPath),
		activeConfig:     config.Deployment,
		configContent:    append([]byte(nil), config.ConfigContent...),
	}
	if server.activeConfig != nil {
		hash, err := deploymentconfig.Hash(server.activeConfig)
		if err != nil {
			return nil, fmt.Errorf("qaqd: hash deployment config: %w", err)
		}
		server.configHash = hash
		server.reloadedAt = time.Now().UTC()
		if len(server.configContent) == 0 && server.configPath != "" {
			content, err := os.ReadFile(server.configPath)
			if err != nil {
				return nil, fmt.Errorf("qaqd: read deployment config: %w", err)
			}
			server.configContent = content
		}
	}
	server.migration.Store(config.Migration)
	server.handler = server.routes()
	return server, nil
}

// NewServer is an alias for New.
func NewServer(config Config) (*Server, error) { return New(config) }

// ReloadMigration atomically replaces the migration rollout configuration and
// emits a best-effort audit trace when telemetry is configured.
func (s *Server) ReloadMigration(config migrationflag.Config) error {
	return s.ReloadMigrationWithTrace(context.Background(), migrationReloadOperation, "", func() (migrationflag.Config, error) {
		return config, nil
	})
}

func (s *Server) applyMigrationConfig(config migrationflag.Config) error {
	if config.DefaultMode == "" {
		config.DefaultMode = migrationflag.ModeLegacy
	}
	if err := config.Validate(); err != nil {
		return err
	}
	if s == nil {
		return fmt.Errorf("qaqd: server is nil")
	}
	s.migration.Store(config)
	return nil
}

func (s *Server) migrationConfig() migrationflag.Config {
	if s != nil {
		if value := s.migration.Load(); value != nil {
			return value.(migrationflag.Config)
		}
	}
	return migrationflag.Config{DefaultMode: migrationflag.ModeLegacy}
}

// Handler returns the assembled HTTP handler.
func (s *Server) Handler() http.Handler {
	if s == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			apierr.WriteHTTP(w, "", apierr.New(apierr.CodeInternal, "qaqd unavailable"))
		})
	}
	return s.handler
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.Handler().ServeHTTP(w, r) }

func (s *Server) routes() http.Handler {
	public := http.NewServeMux()
	public.HandleFunc("GET /healthz", s.health)
	public.HandleFunc("GET /readyz", s.ready)

	metrics := http.NewServeMux()
	metrics.HandleFunc("GET /metrics", s.metrics)

	api := http.NewServeMux()
	api.HandleFunc("POST /v1/search", s.traceHandler("search", s.handleSearch))
	api.HandleFunc("POST /v1/fetch/evidence", s.traceHandler("fetch_evidence", s.handleFetchEvidence))
	api.HandleFunc("POST /v1/fetch/document", s.traceHandler("fetch_document", s.handleFetchDocument))
	api.HandleFunc("POST /v1/resolve", s.traceHandler("resolve", s.handleResolve))
	api.HandleFunc("POST /v1/jobs", s.traceHandler("job_submit", s.handleCreateJob))
	api.HandleFunc("GET /v1/jobs/lookup", s.traceHandler("job_lookup", s.handleLookupJob))
	api.HandleFunc("GET /v1/jobs/{job_id}", s.traceHandler("job_get", s.handleGetJob))
	api.HandleFunc("POST /v1/jobs/{job_id}/cancel", s.traceHandler("job_cancel", s.handleCancelJob))
	api.HandleFunc("POST /v1/uploads", s.traceHandler("upload_create", s.handleCreateUpload))
	api.HandleFunc("PUT /v1/uploads/{upload_id}/files/{file_id}", s.traceHandler("upload_file", s.handleUploadFile))
	api.HandleFunc("POST /v1/uploads/{upload_id}/commit", s.traceHandler("upload_commit", s.handleCommitUpload))
	api.HandleFunc("GET /v1/uploads/{upload_id}", s.traceHandler("upload_get", s.handleGetUploadSession))
	if !s.disableLegacy {
		api.HandleFunc("POST /v1/ingest", s.handleLegacyIngest)
		api.HandleFunc("POST /v1/retrieve", s.handleLegacyRetrieve)
		api.HandleFunc("POST /v1/feedback", s.handleLegacyFeedback)
		api.HandleFunc("POST /v1/feedback/regression", s.handleLegacyRegression)
		api.HandleFunc("POST /v1/feedback/rollback", s.handleLegacyRollback)
		api.HandleFunc("POST /v1/entries", s.handleLegacyEntries)
	}
	api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeNotFound, "route not found"))
	})

	root := http.NewServeMux()
	root.Handle("/healthz", transport.RequestContextMiddleware(transport.RecoveryMiddleware(s.logger)(public)))
	root.Handle("/readyz", transport.RequestContextMiddleware(transport.RecoveryMiddleware(s.logger)(public)))
	root.Handle("/metrics", transport.RequestContextMiddleware(transport.RecoveryMiddleware(s.logger)(
		transport.BearerAuthMiddleware(s.authenticator)(metrics),
	)))
	root.Handle("/", transport.RequestContextMiddleware(transport.RecoveryMiddleware(s.logger)(
		transport.BearerAuthMiddleware(s.authenticator)(api),
	)))
	return root
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if s.telemetry != nil {
		s.telemetry.HealthHandler(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if s.telemetry != nil {
		s.telemetry.ReadyHandler(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if s.telemetry != nil {
		s.telemetry.MetricsHandler().ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, "# HELP qaq_up Whether qaqd is ready.\n# TYPE qaq_up gauge\nqaq_up 1\n")
}

type requestContextInput struct {
	TenantID           string `json:"tenant_id"`
	ProjectID          string `json:"project_id"`
	OrgID              string `json:"org_id"`
	PolicyID           string `json:"policy_id"`
	KnowledgeProfileID string `json:"knowledge_profile_id"`
	RequestID          string `json:"request_id"`
	TraceID            string `json:"trace_id"`
}

func (s *Server) buildContext(ctx context.Context, input *requestContextInput, defaultProjectID, defaultOrgID string) (*commonv1.RequestContext, *policy.Snapshot, error) {
	requestContext, snapshot, _, err := s.buildContextWithProfile(ctx, input, defaultProjectID, defaultOrgID)
	return requestContext, snapshot, err
}

// buildContextWithProfile resolves the policy and knowledge-profile snapshots
// once per request. The profile is deliberately resolved only after policy
// validation so both snapshots describe the same authorized request scope.
func (s *Server) buildContextWithProfile(ctx context.Context, input *requestContextInput, defaultProjectID, defaultOrgID string) (*commonv1.RequestContext, *policy.Snapshot, *kprofile.Snapshot, error) {
	claims, ok := transport.ClaimsFromContext(ctx)
	if !ok {
		return nil, nil, nil, apierr.New(apierr.CodeUnauthorized, "authenticated claims are required")
	}
	if strings.TrimSpace(claims.TenantID) == "" {
		return nil, nil, nil, apierr.New(apierr.CodeForbidden, "authenticated identity has no tenant")
	}
	if strings.TrimSpace(claims.TenantID) == store.OpsTenantID {
		return nil, nil, nil, apierr.New(apierr.CodeForbidden, "tenant_id qaq-ops is reserved for operational audit")
	}
	if input != nil && strings.TrimSpace(input.TenantID) == store.OpsTenantID {
		return nil, nil, nil, apierr.New(apierr.CodeForbidden, "tenant_id qaq-ops is reserved for operational audit")
	}
	if input != nil && input.TenantID != "" && input.TenantID != claims.TenantID {
		return nil, nil, nil, apierr.New(apierr.CodeForbidden, "tenant_id does not match authenticated identity")
	}

	projectID := defaultProjectID
	orgID := defaultOrgID
	policyID := ""
	profileID := s.defaultProfileID()
	if input != nil {
		if input.ProjectID != "" {
			projectID = input.ProjectID
		}
		if input.OrgID != "" {
			orgID = input.OrgID
		}
		policyID = input.PolicyID
		if input.KnowledgeProfileID != "" {
			profileID = input.KnowledgeProfileID
		}
	}
	if projectID != "" && !identifierPattern.MatchString(projectID) {
		return nil, nil, nil, apierr.New(apierr.CodeBadRequest, "invalid project_id")
	}
	if orgID != "" && !identifierPattern.MatchString(orgID) {
		return nil, nil, nil, apierr.New(apierr.CodeBadRequest, "invalid org_id")
	}
	if policyID != "" && !policyIDPattern.MatchString(policyID) {
		return nil, nil, nil, apierr.New(apierr.CodeBadRequest, "invalid policy_id")
	}
	if !profileIDPattern.MatchString(profileID) {
		return nil, nil, nil, apierr.New(apierr.CodeBadRequest, "invalid knowledge_profile_id")
	}
	if projectID != "" && !claims.CanSee("project:"+projectID, projectID) {
		return nil, nil, nil, apierr.New(apierr.CodeForbidden, "project access denied")
	}
	if orgID != "" && !claims.CanSee("org:"+orgID, projectID) {
		return nil, nil, nil, apierr.New(apierr.CodeForbidden, "organization access denied")
	}
	policyLoader := s.policyLoader()
	if policyLoader == nil {
		return nil, nil, nil, apierr.New(apierr.CodeInternal, "policy loader is not configured")
	}
	snapshot, err := policyLoader.Resolve(ctx, claims.TenantID, projectID, policyID)
	if err != nil {
		return nil, nil, nil, err
	}
	if snapshot == nil {
		return nil, nil, nil, apierr.New(apierr.CodeInternal, "policy loader returned an empty snapshot")
	}
	if snapshot.TenantID != claims.TenantID || snapshot.ProjectID != projectID {
		return nil, nil, nil, apierr.New(apierr.CodeInternal, "policy snapshot context mismatch")
	}
	profileSnapshot, err := s.loadKnowledgeProfile(ctx, claims.TenantID, projectID, profileID)
	if err != nil {
		return nil, nil, nil, err
	}
	requestID := transport.RequestIDFromContext(ctx)
	traceID := transport.TraceIDFromContext(ctx)
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		traceID = spanContext.TraceID().String()
	}
	if input != nil {
		if input.RequestID != "" {
			if !identifierPattern.MatchString(input.RequestID) {
				return nil, nil, nil, apierr.New(apierr.CodeBadRequest, "invalid request_id")
			}
			requestID = input.RequestID
		}
		if input.TraceID != "" {
			if !identifierPattern.MatchString(input.TraceID) {
				return nil, nil, nil, apierr.New(apierr.CodeBadRequest, "invalid trace_id")
			}
			setTraceField(ctx, "client_trace_id", input.TraceID)
		}
	}
	requestContext := &commonv1.RequestContext{
		TenantId:                claims.TenantID,
		ActorOrServiceIdentity:  claims.Subject,
		RequestId:               requestID,
		TraceId:                 traceID,
		PolicyId:                snapshot.PolicyID,
		PolicyVersion:           snapshot.PolicyVersion,
		ConfigHash:              snapshot.ConfigHash,
		ProjectId:               projectID,
		OrgId:                   orgID,
		KnowledgeProfileId:      profileSnapshot.ProfileID,
		KnowledgeProfileVersion: profileSnapshot.ProfileVersion,
		KnowledgeConfigHash:     profileSnapshot.ConfigHash,
		SchemaVersion:           SchemaVersion,
	}
	setTraceRequestContext(ctx, requestContext)
	return requestContext, snapshot, profileSnapshot, nil
}

func (s *Server) defaultProfileID() string {
	if s == nil {
		return defaultKnowledgeProfileID
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	if s.DefaultProfileID != "" {
		return s.DefaultProfileID
	}
	return defaultKnowledgeProfileID
}

func (s *Server) loadKnowledgeProfile(ctx context.Context, tenantID, projectID, profileID string) (*kprofile.Snapshot, error) {
	provider := s.profileProvider()
	if provider == nil {
		return nil, apierr.New(apierr.CodeInternal, "knowledge profile provider is not configured")
	}
	snapshot, err := provider.Load(ctx, tenantID, projectID, profileID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if errors.Is(err, kprofile.ErrUnknownProfile) && profileID != defaultKnowledgeProfileID {
			return nil, apierr.New(apierr.CodeBadRequest, "unknown knowledge_profile_id: "+profileID)
		}
		return nil, apierr.New(apierr.CodeInternal, "knowledge profile could not be resolved")
	}
	if snapshot == nil {
		return nil, apierr.New(apierr.CodeInternal, "knowledge profile provider returned an empty snapshot")
	}
	if snapshot.TenantID != tenantID || snapshot.ProjectID != projectID {
		return nil, apierr.New(apierr.CodeInternal, "knowledge profile snapshot context mismatch")
	}
	if snapshot.ProfileID != profileID {
		return nil, apierr.New(apierr.CodeInternal, "knowledge profile snapshot identity mismatch")
	}
	return snapshot, nil
}

func decodeJSON(r *http.Request, target any) error {
	if r.Body == nil {
		return apierr.New(apierr.CodeBadRequest, "request body is required")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		return apierr.New(apierr.CodeBadRequest, "read request body")
	}
	if len(body) > maxRequestBody {
		return apierr.New(apierr.CodeBadRequest, "request body is too large")
	}
	return decodeStrictJSON(body, target)
}

func decodeOptionalJSON(r *http.Request, target any) error {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		return apierr.New(apierr.CodeBadRequest, "read request body")
	}
	if len(body) > maxRequestBody {
		return apierr.New(apierr.CodeBadRequest, "request body is too large")
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	return decodeStrictJSON(body, target)
}

func decodeStrictJSON(body []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return apierr.New(apierr.CodeBadRequest, "invalid JSON request: "+err.Error())
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return apierr.New(apierr.CodeBadRequest, "request body must contain one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		apierr.WriteHTTP(w, "", apierr.New(apierr.CodeInternal, "encode response"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

func marshalProto(message proto.Message) (json.RawMessage, error) {
	if message == nil {
		return json.RawMessage("null"), nil
	}
	encoded, err := (protojson.MarshalOptions{EmitUnpopulated: true, UseProtoNames: true}).Marshal(message)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

func marshalProtoSlice[T proto.Message](messages []T) (json.RawMessage, error) {
	items := make([]json.RawMessage, 0, len(messages))
	for _, message := range messages {
		encoded, err := marshalProto(message)
		if err != nil {
			return nil, err
		}
		items = append(items, encoded)
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

func requestID(ctx context.Context) string { return transport.RequestIDFromContext(ctx) }

func validateSchemaVersion(value string) error {
	if value == "" || value == SchemaVersion || value == "1.0" {
		return nil
	}
	return apierr.New(apierr.CodeUnsupportedFormat, "unsupported schema_version")
}

func validateQuery(value string) error {
	if strings.TrimSpace(value) == "" {
		return apierr.New(apierr.CodeBadRequest, "query_text is required")
	}
	if utf8.RuneCountInString(value) > 8192 {
		return apierr.New(apierr.CodeBadRequest, "query_text is too long")
	}
	return nil
}

func dependencyError(code apierr.Code, message string) error {
	return apierr.New(code, message)
}

func timeoutError(err error, code apierr.Code) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return apierr.New(code, "request deadline exceeded")
	}
	return err
}

func parseDeadline(value *string) (*time.Time, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, *value)
	if err != nil {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid deadline")
	}
	if !parsed.After(time.Now()) {
		return nil, apierr.New(apierr.CodeBadRequest, "deadline must be in the future")
	}
	return &parsed, nil
}

func enumName(value fmt.Stringer, prefix string) string {
	name := value.String()
	return strings.ToLower(strings.TrimPrefix(name, prefix))
}
