# QAQ Arch Go 包接口基线

> generated_at: 2026-12-06
> status: implementation_baseline

本文件定义 M1 最小垂直切片的包边界。实现可以增加未导出 helper，但不得无说明修改下列跨包签名。

## internal/apierr

```go
type Code string

const (
    CodeUnauthorized Code = "unauthorized"
    CodeForbidden Code = "forbidden"
    CodeBadRequest Code = "bad_request"
    CodeUnsupportedFilter Code = "unsupported_filter"
    CodeUnsupportedFormat Code = "unsupported_format"
    CodeValidationFailed Code = "validation_failed"
    CodeNotFound Code = "not_found"
    CodeConflict Code = "conflict"
    CodeVersionConflict Code = "version_conflict"
    CodeIdempotencyConflict Code = "idempotency_conflict"
    CodeAmbiguousSourceRef Code = "ambiguous_source_ref"
    CodeRateLimited Code = "rate_limited"
    CodeWorkerUnavailable Code = "worker_unavailable"
    CodeIndexUnavailable Code = "index_unavailable"
    CodeEmbeddingUnavailable Code = "embedding_unavailable"
    CodeFactStoreUnavailable Code = "fact_store_unavailable"
    CodeRequestTimeout Code = "request_timeout"
    CodeEmbeddingTimeout Code = "embedding_timeout"
    CodeLegacySyncTimeout Code = "legacy_sync_timeout"
    CodeInternal Code = "internal"
)

type Error struct {
    Code Code `json:"code"`
    Message string `json:"message"`
    Retryable bool `json:"retryable"`
    RequestID string `json:"request_id"`
    Details map[string]any `json:"details"`
}

func New(code Code, message string) *Error
func (e *Error) Error() string
func (e *Error) WithRequestID(string) *Error
func (e *Error) WithDetail(string, any) *Error
func Status(code Code) int
func FromError(error, string) *Error
func WriteHTTP(http.ResponseWriter, string, error)
func LegacyStatus(error) (int, *Error)
```

要求：`Error` 实现 `Unwrap() error`；`FromError` 不得把已知 `*Error` 吞掉；旧同步映射 409/403/400/503/504。

## internal/identity

```go
type Claims struct {
    Subject string
    TenantID string
    Projects []string
    Orgs []string
    Scopes []string
    GlobalWrite bool
    AllAccess bool
}

func (c Claims) CanSee(scope, projectID string) bool
func (c Claims) CanWriteScope(scope, projectID string) bool
func (c Claims) CanWriteAnyScope() bool
func (c Claims) CanSeeAnyScope() bool
func (c Claims) HasScope(scope string) bool

type Token struct {
    Token string
    Claims Claims
}

type Authenticator interface {
    Authenticate(ctx context.Context, token string) (Claims, error)
}

func NewStaticAuthenticator([]Token) *StaticAuthenticator
func ParseBearer(string) (string, bool)
func ServiceClaims(serviceName, tenantID string, scopes ...string) Claims
```

要求：未知 token 与缺失 token 都返回 401；`global` 写入必须 `GlobalWrite` 或 `AllAccess`。

## internal/tenant

```go
const InternalTenantID = "internal"
func ContentHash(tenantID, scope, projectID, path, section string, blockIdx int, text string) string
func EntryID(contentHash string) string
func ChunkID(entryID string) string
```

要求：internal 保持 v1 哈希；非 internal 使用 tenant-aware v2，避免跨租户主键碰撞。

## internal/migrationflag

```go
type Mode string
const ( ModeLegacy Mode = "legacy"; ModeDual Mode = "dual"; ModeNew Mode = "new" )
type Config struct {
    DefaultMode Mode
    TenantModes map[string]Mode
    ProjectModes map[string]Mode
    ScopeModes map[string]Mode
}
func (*Config) Validate() error
func (Config) Resolve(tenantID, projectID, scope string) Mode
func (Config) LegacySyncAllowed(tenantID, projectID, scope string) bool
func UpdateFile(path, tenantID, projectID, scope string, mode Mode) error
func UpdateFileValidated(path, tenantID, projectID, scope string, mode Mode, validate func(string) error) error
func ClearFile(path, tenantID, projectID, scope string) error
```

要求：迁移开关独立于 PolicySnapshot；配置文件更新必须临时文件校验后原子替换。

## internal/migration

```go
type Options struct {
    SourcePath string
    TargetPath string
    TenantID string
    Actor string
    BatchSize int
    BusyTimeoutMS int
}
type Report struct { /* schema_version/ok/stage/tables/event_chain/states/... */ }
func New(Options) (*Migrator, error)
func (*Migrator) Expand(context.Context) (Report, error)
func (*Migrator) Backfill(context.Context) (Report, error)
func (*Migrator) Verify(context.Context) (Report, error)
func (*Migrator) Status(context.Context) (Report, error)
```

要求：源库始终只读；legacy backfill 只允许 internal；源带 tenant_id 时按 tenant 过滤；SourceRef 已有值原样复制；checkpoint 与数据同事务；Expand 拒绝就地改造 legacy 库。expand/backfill/verify 必须提供 Actor，审计写入 `qaq-ops` 链，不修改 internal 历史链。

## internal/policy

```go
type RecallPolicy struct {
    Dense bool
    BM25 bool
    Entity bool
    Title bool
    Time bool
    PerChannelK int
    BM25K int
    RRFK int
    PoolCap int
    BM25Theta float64
    BM25QualifiedRank int
}

type Profile struct {
    SchemaVersion string
    PolicyID string
    SearchInlineTextMaxChars int
    FetchEvidenceTextMaxChars int
    FetchDocumentTextMaxChars int
    FetchDocumentPageSize int
    UploadMaxBytes int64
    UploadMaxTotalBytes int64
    UploadChunkSizeBytes int64
    FeedbackEnabled bool
    FeedbackShadowEnabled bool
    FeedbackMaxTargetRefs int
    Recall RecallPolicy
    TopK int
    ContextBudget int
    MinSim float64
}

type Snapshot struct {
    Profile
    TenantID string `json:"tenant_id"`
    ProjectID string `json:"project_id"`
    PolicyVersion string `json:"policy_version"`
    ConfigHash string `json:"config_hash"`
}

type LoaderConfig struct {
    Dir string
    DefaultProfile string
    TenantProfiles map[string]string
    ProjectProfiles map[string]string
}

type Loader struct { /* opaque */ }

func NewLoader(LoaderConfig) (*Loader, error)
func (l *Loader) Resolve(ctx context.Context, tenantID, projectID, policyID string) (*Snapshot, error)
func (l *Loader) Reload(ctx context.Context) error
func DefaultProfile() Profile
func (s *Snapshot) ToProto() *commonv1.PolicySnapshot
func LegacyConfigToProfile(data []byte, policyID string) (Profile, error)
func ConvertLegacyConfig(data []byte, policyID, profileVersion string) ([]byte, error)
```

要求：合并顺序 default→tenant→project；`search_inline_text_max_chars=0` 默认不截断；`ConfigHash=SHA256(canonical JSON)`；Reload 先完整校验再原子替换；所选 base profile 的 `policy_id` 必须保留。旧 config 适配只迁移 `[retrieval]/[recall]` 与 `[credit].context_budget`，其他段显式忽略，未知策略字段失败关闭；context_budget 按旧有效语义只取 credit、缺省 6。

## internal/config

```go
type Config struct {
    SchemaVersion string
    Deployment DeploymentConfig
    Auth AuthConfig
    Services ServicesConfig
    TLS TLSConfig
    Storage StorageConfig
    Snapshot SnapshotConfig
    Embedding EmbeddingConfig
    Policy PolicyConfig
    LegacySync LegacySyncConfig
    Worker WorkerConfig
    Index IndexConfig
    Observability ObservabilityConfig
}

type ServiceConfig struct {
    Listen string
    AdminListen string
    WorkerTarget string
    IndexTarget string
}
func (c ServiceConfig) AdminListenAddress() (string, error)

type ObservabilityConfig struct {
    OTelEndpoint string
    OTelTimeoutMS int
    TraceJSONL string
    PprofEnabled bool
}

func Load(string) (*Config, error)
func Validate(*Config) error
```

TOML 形状以 `deploy/config.example.toml` 为准。`insecure_dev` 只允许 dev + loopback；staging/production 强制 mtls。M4-1 的 admin listener 强制 loopback；缺省由业务端口 +1000 推导；pprof 默认关闭。

## internal/observability

```go
type Config struct {
    OTelEndpoint string
    OTelTimeoutMS int
    TraceJSONL string
    ServiceName string
    ServiceVersion string
    Environment string
}
type Telemetry struct { /* opaque */ }

func New(Config) (*Telemetry, error)
func BuildVersion() string
func WithTraceID(context.Context, string) context.Context
func TraceAttributes(map[string]any) []attribute.KeyValue
func NewAdminServer(string, *Telemetry, bool) (*http.Server, error)
func NewAdminServerWithHandler(string, http.Handler) (*http.Server, error)
func FileSize(string) (int64, error)
func DirectorySize(string) (int64, error)

func (t *Telemetry) Shutdown(context.Context) error
func (t *Telemetry) Logger() *slog.Logger
func (t *Telemetry) Tracer() trace.Tracer
func (t *Telemetry) Start(context.Context, string, map[string]any) (context.Context, trace.Span)
func (t *Telemetry) Trace(context.Context, string, map[string]any)
func (t *Telemetry) MetricsHandler() http.Handler
func (t *Telemetry) AdminHandler(bool) http.Handler
func (t *Telemetry) HealthHandler(http.ResponseWriter, *http.Request)
func (t *Telemetry) ReadyHandler(http.ResponseWriter, *http.Request)
func (t *Telemetry) ObserveHTTP(string, string, string, time.Duration)
func (t *Telemetry) ObserveGRPC(string, string, time.Duration)
func (t *Telemetry) ObserveJobStage(string, string, time.Duration)
func (t *Telemetry) SetJobsBacklog(float64)
func (t *Telemetry) SetJobsClaimable(float64)
func (t *Telemetry) SetWALBytes(float64)
func (t *Telemetry) SetStorageBytes(string, float64)
func (t *Telemetry) SetRecallEngineCache(uint64, uint64)
func (t *Telemetry) SetEmbeddingTokens(uint64, uint64)
func (t *Telemetry) SampleStorage(string, string, string) error
```

要求：JSONL 与 OTLP/HTTP 双写，同一逻辑 span 共用 trace/span ID；权威 `trace_id` 在 span 启动时冻结，客户端 body trace ID 仅记录为 `client_trace_id`。collector 故障不影响业务。Prometheus labels 只允许固定 service/operation/method/status/stage/component/kind，原始 query/token、request/trace ID、version/hash 不得进入 label。admin listener 必须 loopback，pprof 显式开启。

## internal/metricssample

```go
type JobStore interface {
    CountJobBacklog(context.Context) (int64, error)
    CountClaimableJobs(context.Context) (int64, error)
}
type Config struct {
    DatabasePath string
    SnapshotRoot string
    UploadRoot string
    JobStore JobStore
    UsageReporter embed.UsageReporter
}
func Run(context.Context, *observability.Telemetry, Config)
```

要求：启动即采样；backlog/claimable/WAL/token 每 5 秒，存储目录每 30 秒；失败记录日志并保留旧值；context 取消后退出。

## internal/transport

```go
func TraceParentFromContext(context.Context) string
func TraceContextUnaryClientInterceptor() grpc.UnaryClientInterceptor

type GRPCObserver interface {
    ObserveGRPC(method, statusCode string, duration time.Duration)
}
func UnaryServerTelemetryInterceptor(GRPCObserver) grpc.UnaryServerInterceptor
```

要求：HTTP/gRPC 提取并传播 W3C `traceparent`；保留现有 `X-Request-ID`、`X-Trace-ID` 与 gRPC `x-request-id/x-trace-id` 兼容行为；telemetry interceptor 只记录固定 method/status/duration，不观察 payload。

## internal/worker

```go
func (s *Service) ConfigureTelemetry(*observability.Telemetry)
func (s *Service) AdminGetJob(context.Context, *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error)
func (s *Service) ListSnapshotManifests(context.Context, *workerv1.ListSnapshotManifestsRequest) (*workerv1.ListSnapshotManifestsResponse, error)
func (s *Service) RecordOpsAudit(context.Context, *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error)
```

要求：可选注入 telemetry；AdminGetJob/RetryJob/ListSnapshotManifests 允许 qaqd/qaq-admin/qaqctl 同租户跨 actor，业务 GetJob/CancelJob 仍保持 actor 隔离。RecordOpsAudit 仅允许 qaqd 写 knowledge_profile.* 与 config.reload_requested/applied/failed 到 qaq-ops；job retry 审计由 worker 统一写入。snapshot_rollback 通过异步 job 执行，worker 保持唯一写者。

## internal/qaqd

```go
func (s *Server) AdminHandler() http.Handler
func (s *Server) ReloadProfiles(context.Context) error
func (s *Server) ReloadConfigFromDisk(context.Context) error
```

要求：admin HTTP 必须 Bearer + admin:read/admin:write；Knowledge Profile 默认绑定 token tenant，project 按 claims 可见性校验；reload 的 hash 校验与 Provider reload 在同一把锁内完成。global config 还要求 AllAccess，仅 policy/knowledge_profile/migration 可热更新；snapshot rollback 返回异步 JobStatus。

## internal/indexserver

```go
type Config struct {
    SnapshotRoot string
    Telemetry *observability.Telemetry
}
func (s *Service) RestoreActiveSnapshot(context.Context, index.SnapshotManifest, []byte) error
func (s *Service) RestoreActiveSnapshots(context.Context, []index.SnapshotManifest) error
```

要求：Search/FetchEvidence/FetchDocument/GetSnapshot/ActivateSnapshot 生成真实生命周期 trace；字段来自 RequestContext 与响应，不记录 query/payload。RestoreActiveSnapshots 用于进程启动恢复，必须校验路径、checksum、schema 与 dimension，损坏时失败关闭。

## internal/jobs

```go
type JobType string
const (
    JobTypeIngest JobType = "ingest"
    JobTypeFeedback JobType = "feedback"
    JobTypeRegression JobType = "regression"
    JobTypeRollback JobType = "rollback"
    JobTypeEntryUpsert JobType = "entry_upsert"
    JobTypeEntryEdit JobType = "entry_edit"
    JobTypeUploadCommit JobType = "upload_commit"
    JobTypeSnapshotRollback JobType = "snapshot_rollback"
)

type JobState string
const (
    JobStateCreated JobState = "created"
    JobStateUploading JobState = "uploading"
    JobStateUploaded JobState = "uploaded"
    JobStateCommitted JobState = "committed"
    JobStateValidating JobState = "validating"
    JobStateIngesting JobState = "ingesting"
    JobStateIndexing JobState = "indexing"
    JobStateSucceeded JobState = "succeeded"
    JobStateFailed JobState = "failed"
    JobStatePartial JobState = "partial"
    JobStateCancelled JobState = "cancelled"
)

type Job struct {
    ID string
    TenantID string
    Actor string
    JobType JobType
    IdempotencyKey string
    RequestHash string
    Status JobState
    Stage string
    Attempts int
    LastErrorCode string
    LastErrorMessage string
    ResultRef string
    FactSeq int64
    StateVersion int64
    Revision int64
    IndexVersion string
    RequestID string
    TraceID string
    PolicyID string
    PolicyVersion string
    ConfigHash string
    KnowledgeProfileID string
    KnowledgeProfileVersion string
    KnowledgeConfigHash string
    ProjectID string
    OrgID string
    Payload []byte
    CreatedAt time.Time
    UpdatedAt time.Time
    FinishedAt *time.Time
    DeadLettered bool
    LeaseOwner string
    LeaseUntil *time.Time
}

func IsTerminal(JobState) bool
func CanTransition(JobState, JobState) bool
```

## internal/store

```go
type DB struct { /* opaque */ }

func OpenRW(path string, busyTimeoutMS int) (*DB, error)
func OpenRO(path string, busyTimeoutMS int) (*DB, error)
func (d *DB) Migrate(context.Context) error
func (d *DB) Close() error
func (d *DB) ReadTx(context.Context) (*sqlx.Tx, error)
func (d *DB) WriteTx(context.Context) (*sqlx.Tx, error)
func (d *DB) RW() *sqlx.DB
func (d *DB) RO() *sqlx.DB

type JobStore interface {
    SubmitJob(context.Context, jobs.Job) (jobs.Job, bool, error)
    FindJobByIdempotencyKey(context.Context, string, string, jobs.JobType, string) (jobs.Job, error)
    GetJob(context.Context, string) (jobs.Job, error)
    UpdateJobState(context.Context, string, jobs.JobState, string, int, *apierr.Error, string, int64, int64, string) error
    UpdateJobStateWithLease(context.Context, string, string, int, jobs.JobState, string, int, *apierr.Error, string, int64, int64, string) error
    ClaimJob(context.Context, string, time.Time) (jobs.Job, bool, error)
    ClaimJobWithLease(context.Context, string, time.Time, time.Duration) (jobs.Job, bool, error)
    RenewJobLease(context.Context, string, string, int, time.Time, time.Duration) (bool, error)
    DeferJobRetry(context.Context, string, int, *apierr.Error, time.Time) error
    DeferJobRetryWithLease(context.Context, string, string, int, *apierr.Error, time.Time) error
    CancelJob(context.Context, string) error
}

// SQLiteJobStore 额外提供只读指标计数，不扩展 JobStore 接口。
func (s *SQLiteJobStore) CountJobBacklog(context.Context) (int64, error)
func (s *SQLiteJobStore) CountClaimableJobs(context.Context) (int64, error)

type Event struct {
    TenantID string
    Seq int64
    WallTS int64
    Actor string
    Payload []byte
    PrevHash string
    Hash string
}

func AppendEventTx(context.Context, *sqlx.Tx, string, string, []byte) (Event, error)
func VerifyChain(context.Context, *DB, string) error

const OpsTenantID = "qaq-ops"
type OpsAuditEvent struct {
    SchemaVersion string
    Event string
    Actor string
    RequestID string
    Details map[string]any
}
func AppendOpsEventTx(context.Context, *sqlx.Tx, string, string, string, map[string]any) (Event, error)

type SnapshotManifest struct {
    TenantID string
    IndexVersion string
    FactSeq int64
    SchemaVersion string
    Checksum string
    ArtifactURI string
    CreatedAt time.Time
    EmbeddingModel string
    Dimension int
}

func SaveSnapshotManifest(context.Context, *DB, SnapshotManifest) error
func GetSnapshotManifest(context.Context, *DB, string, string) (SnapshotManifest, error)
func ListSnapshotManifests(context.Context, *DB, string) ([]SnapshotManifest, error)
func SetActiveSnapshot(context.Context, *DB, SnapshotManifest) error
func GetActiveSnapshot(context.Context, *DB, string) (SnapshotManifest, error)
func ListActiveSnapshots(context.Context, *DB) ([]SnapshotManifest, error)
```

要求：jobs 唯一键 `(tenant_id, actor, job_type, idempotency_key)`；事件链按 tenant；qaqd/qaq-index 只读连接 `mode=ro&query_only=ON`；worker 写事务 `BEGIN IMMEDIATE`。schema v8 的 `active_snapshots` 是 index 重启恢复的权威 pointer；orphan pointer 必须失败关闭。

## internal/backup

```go
type CreateOptions struct {
    DatabasePath, SnapshotRoot, UploadRoot, OutputDir string
    Mode string
    ConfirmStopped bool
}
type RestoreOptions struct {
    BackupDir, DatabasePath, SnapshotRoot, UploadRoot string
    Force bool
    ConfirmStopped bool
}
type Report struct {
    SchemaVersion, Mode, OutputDir, DatabaseSHA256 string
    FileCount int
    TotalBytes int64
    ActiveSnapshots int
    DurationMS int64
}
func Create(context.Context, CreateOptions) (Report, error)
func Verify(context.Context, string) (Report, error)
func Restore(context.Context, RestoreOptions) (Report, error)
```

要求：online 使用 SQLite `VACUUM INTO`；offline 必须显式确认服务停止；bundle 路径全部相对且拒绝逃逸；verify 在 restore 前强制执行；默认拒绝覆盖，`--force` 才覆盖 bundle 内路径；替换既有数据库还要求 `ConfirmStopped`，此时可清理该数据库的陈旧 sidecar，其他无关文件保留。

## internal/upload

```go
const (
    MaxFiles = 100
    MaxFileBytes int64 = 32 << 20
)

type FileManifest struct {
    FileID string
    Path string
    Format string
    SizeBytes int64
    SHA256 string
}

func ValidateManifest([]FileManifest, int64, int64) error
func SafePathComponent(string) bool
func SafeRelativePath(string) bool
func ManifestSHA256([]FileManifest) string
```

要求：qaqd 与 worker 共用同一 manifest/hash/路径规则；policy 只能降低单文件上限，不能越过传输硬上限。

## internal/store（上传扩展）

```go
type UploadFile struct { /* persisted file state, artifact URI, ingested_at, error */ }
type UploadSession struct { /* job/session/manifest/policy limits/fact_seq/index_version */ }
type UploadStore struct { /* opaque */ }

func NewUploadStore(*DB) *UploadStore
func (s *UploadStore) CreateSession(context.Context, jobs.Job, UploadSession, []UploadFile) (UploadSession, bool, error)
func (s *UploadStore) GetSession(context.Context, string) (UploadSession, error)
func (s *UploadStore) GetSessionByJobID(context.Context, string) (UploadSession, error)
func (s *UploadStore) RecordFile(context.Context, string, string, string, int64, string) (UploadSession, error)
func (s *UploadStore) Commit(context.Context, string, string, string) (UploadSession, error)
func (s *UploadStore) MarkFileIngested(context.Context, string, string, int64) error
func (s *UploadStore) MarkFileFailed(context.Context, string, string, string, string) error
```

要求：upload metadata/artifact 只能由 worker 写；create/record/commit 必须与 job/event/outbox 同事务；未提交上传不可被 claim。

## internal/feedback

```go
// Pure port of the legacy shadow baseline; no I/O or database writes.
func Project([]Record, map[string]Binding) (*Projection, error)
func ApplyRecord(*Projection, Record, map[string]Binding) error
func EvaluateGate(GateInput) GateResult
func ParseGateMetrics([]byte) (Metrics, error)
func ResolveTargetWith(EntryResolver, string, TargetRequest) (TargetRef, error)
func EmptyState(string) State
func StateHash(State) string
```

要求：worker 负责事件链、授权与持久化；纯函数包不得修改 retrieval facts。

## internal/anchor

```go
type Ref struct { Path, Section string; BlockIdx int }
type Entry struct {
    ID, Path, Section string
    BlockIdx int
    Text, QuotePrefix, QuoteSuffix string
    Status string
    Version int64
}
type Result struct { Entry *Entry; State, Note string }

func Parse(string) (Ref, error)
func (Ref) String() string
func MakeRef(string, string, int) string
func Fingerprint(string) (prefix, suffix string)
func Quote(string) string
func SameFingerprint(Entry, Entry) bool
func QuoteMatches(Entry, string) bool
func AnchorStateFor(Entry, []Entry) string
func Resolve([]Entry, Ref, string) Result
func ResolveRef([]Entry, string) Result
func ResolveRefQuote([]Entry, string, string) Result
```

要求：纯确定性、无 IO；指纹生成侧 TrimSpace、16 rune，比较侧保留原始 quote，大小写与首尾/内部空白均敏感；跨块摘录重定位保持旧实现首个匹配语义；suffix 不参与四级 resolve，只用于 retrieve anchor_state。

## internal/index

```go
type Item struct {
    ChunkID string
    EntryID string
    EvidenceID string
    Text string
    Path string
    Section string
    BlockIdx int
    QuotePrefix string
    QuoteSuffix string
    Status string
    SourceType string
    Scope string
    ProjectID string
    TenantID string
    SourceRef string
    CanonicalID string
    SupersedesID string
    Version int64
    Date string
    Vec []float32
    Alias bool
    Conflict bool
    ConflictWith []string
    AnchorState string
}

type Document struct {
    DocID string
    Path string
    Version int64
    Text string
    ContentHash string
    TenantID string
    ProjectID string
}

type SnapshotManifest struct {
    TenantID string
    IndexVersion string
    FactSeq int64
    SchemaVersion string
    Checksum string
    ArtifactURI string
    CreatedAt time.Time
    EmbeddingModel string
    Dimension int
}

type Snapshot struct {
    Manifest SnapshotManifest
    Items []Item
    Documents []Document
}

type Backend interface {
    Load(context.Context, SnapshotManifest, []byte) (*Snapshot, error)
    Active() *Snapshot
    Search(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error)
    FetchEvidence(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error)
    FetchDocument(context.Context, *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error)
    Activate(context.Context, SnapshotManifest, []byte) error
}

func NewMemoryBackend() *MemoryBackend
func (b *MemoryBackend) CacheStats() (hits, misses uint64)

// BuildArtifact keeps fixed fact_seq semantics; BuildCurrentArtifact selects the
// current tenant water level inside one read transaction for upload publication.
func BuildCurrentArtifact(context.Context, *store.DB, string, string, string, int) (SnapshotManifest, []byte, error)
```

要求：Search 返回 raw pool + representatives；默认不截断；tenant/project/org 过滤；qualified 过滤；正典优先折叠；维度不匹配 fail-closed。`SearchRequest.min_sim` 为 optional dense 门槛，presence 保留显式 0，缺省仅旧客户端兼容按 0.55；`FetchEvidenceRequest.resolve_quote` presence 启用四级锚点重定位，`visibility` 必须由 qaqd 从 claims 解析，普通 fetch 仍保持精确选择与 409 歧义语义；resolve 支持 SourceRef/evidence_id/entry_id/fetch_handle。索引 `Item` 附加保存 `block_idx/quote_prefix/quote_suffix`，artifact schema 仍为 additive v1。

## internal/embed

```go
type Embedder interface {
    Embed(context.Context, string) ([]float32, error)
    EmbedBatch(context.Context, []string) ([][]float32, error)
    Model() string
    Dimension() int
}

type TokenUsage struct {
    PromptTokens uint64
    TotalTokens uint64
}
type UsageReporter interface {
    Usage() TokenUsage
}

func NewDeterministic(string, int) Embedder
func NewOpenAI(string, string, string, int, time.Duration) Embedder
```

要求：`UsageReporter` 是可选接口；只有 provider 实际返回 usage 且响应校验成功后才累计 token。

## internal/ingest

```go
type Entry struct {
    ID string
    Path string
    Section string
    BlockIdx int
    Text string
    Scope string
    ProjectID string
    TenantID string
    Status string
    SourceType string
    Version int64
    SourceRef string
    ContentHash string
}

func NormalizeMarkdown(path, content, scope, projectID, tenantID, sourceType string) ([]Entry, error)
func ContentHash(scope, projectID, path, section string, blockIdx int, text string) string
func EntryID(contentHash string) string
func ChunkID(entryID string) string
func SourceRef(path, section string, blockIdx int) string

type Result struct {
    EntryIDs []string
    ChunkCount int
    FactSeq int64
    IndexVersion string
}

type Service struct { /* opaque */ }
func NewService(*store.DB, embed.Embedder, string) *Service
func (s *Service) HandleIngest(context.Context, jobs.Job) (Result, error)

type EntryWrite struct {
    ID string
    Path string
    Section string
    BlockIdx int
    Text string
    Scope string
    ProjectID string
    Status string
    SourceType string
    Version int64
    SupersedesID string
    AliasOf string
    ConflictWith []string
    SourceRef string
}
type EntryWriteResult struct { /* entry_ids/chunk_count/event_seq/idempotent/superseded */ }
func (s *Service) HandleEntryUpsert(context.Context, jobs.Job, EntryWrite) (EntryWriteResult, error)
func (s *Service) HandleEntryEdit(context.Context, jobs.Job, string, EntryWrite, string) (EntryWriteResult, error)
```

要求：`AliasOf/ConflictWith` 仅新建 entry 时设置；既有 entry 同内容变更返回 409。`Version` 对新 entry 是初始版本，对既有 entry 是期望当前版本；服务端负责 supersede 递增。关系目标必须同 tenant/project/scope。

## internal/governance

```go
type Signal struct { Fresh, Auth, ScopeFit, Anchor, Conflict float64 }
type Params struct { /* credit-v1 coefficients */ }
func DefaultParams() Params
func NewCalculator(Params) *Calculator
func (*Calculator) Evidence(Signal) float64
func (*Calculator) Answer(int, []float64, bool) float64
func NormalizeSims([]float64) []float64
func (*Calculator) Fuse(float64, float64) float64
func (*Calculator) Trigger(int, float64, bool, int) (string, string)
func LowestSignal([]Signal) string
func SelectEvidence([]EvidenceCandidate, int, string) SelectionResult
func AuthFor(string, bool) float64
func FreshFor(string) float64
func AnchorFor(string) float64
func ScopeFitForProjects(string, []string) float64
func EvaluateMachineLiveness(LivenessInput) Liveness
func ValidateLiveness(Liveness) error
func ValidateTransition(string, string) error
```

要求：纯函数、无 IO；credit-v1 公式、默认权重、Reason/error 字符串与旧实现 golden 逐字等价。Trust/Fuse 与 manifest Normalize 不在当前范围。

## internal/toml

```go
func ParseFile(path string) (map[string]any, error)
func Parse(data []byte) (map[string]any, error)
type Error struct { Path string; Line int; Message string; Err error }
```

要求：严格子集，支持 table、array-of-tables、多行/嵌套数组、inline table；重复、冲突、未闭合值失败关闭并带 file:line。现有 policy/config parser 不受影响。

## internal/kprofile

```go
type Provider interface {
    Load(context.Context, string, string, string) (*Snapshot, error)
    Reload(context.Context) error
}
type ProfileLister interface {
    List(context.Context) ([]Snapshot, error)
}
type FileConfig struct {
    Dir string
    DefaultProfile string
    TenantProfiles map[string]string
    ProjectProfiles map[string]string
}
func NewFileProvider(FileConfig) (*FileProvider, error)
func Compile([]byte) (*Snapshot, error)
func CompileFile(string) (*Snapshot, error)
func Validate(*Snapshot) error
func ConfigHash(*Snapshot) (string, error)
func CacheKey(policyID, policyVersion, policyConfigHash, profileID, profileVersion, profileConfigHash string) string
func (*Snapshot) ToProto() *commonv1.KnowledgeProfileSnapshot
```

要求：KnowledgeProfileSnapshot 独立于 PolicySnapshot；default→tenant→project，标量覆盖、表/数组整组替换；先全量校验再原子发布；config_hash 覆盖 visibility/mapping/status/timeline/liveness/credit/defaults/compatibility。
