# QAQ Arch 契约基线

> generated_at: 2026-12-05
> status: construction_baseline
> 权威上游：`../qaq-agent/bench-results/analysis/接口冻结-架构演进-2026-12-05.md` §9

本文件把已批准的高层决策转成并行施工时的最低契约。它不替代 OpenAPI、Protobuf 或 JSON Schema；三者必须与本文件一致。

## 1. 通用规则

- 对外：HTTP/JSON + OpenAPI 3.1，路径大版本 `/v1`，消息带 `schema_version`。
- 对内：`qaqd ↔ qaq-index`、`qaqd ↔ qaq-worker` 使用 gRPC/Protobuf。
- 所有请求上下文至少包含：`tenant_id`、`actor_or_service_identity`、`request_id`、`trace_id`、`policy_id`、`policy_version`、`config_hash`、`project_id`、`org_id`、`knowledge_profile_id`、`knowledge_profile_version`、`knowledge_config_hash`。
- 用户身份使用静态 Bearer/Claims；服务身份使用 mTLS。开发模式只能是显式 `insecure_dev` 或本地证书，生产强制 mTLS。
- 错误信封统一为 `code/message/retryable/request_id/details`。旧同步适配必须映射回原 HTTP 语义，不能把 terminal error 统一改成 500 或 202。
- 新写路径为异步 job；旧 `/v1` 同步写接口保留一个发布周期。

## 2. 身份与授权

`Claims` 最低字段：

```text
subject, tenant_id, projects[], orgs[], scopes[], global_write, all_access
```

授权谓词保持旧实现语义：

- `AllAccess` 内部全权；
- `global` 读取对所有已认证身份可见；
- `project:<id>` 需要 `projects` 命中；
- `org:<id>` 需要 `orgs` 命中；
- `global` 写入必须显式 `global_write`；
- 普通 Plugin 不能获得 admin scope。

## 3. PolicySnapshot

- profile 合并顺序：`default → tenant → project`。
- 请求只能选择 `policy_id`，不能任意覆盖旋钮。
- `PolicySnapshot` 采用扁平 canonical 形状，必须包含 `schema_version/policy_id/policy_version/config_hash/tenant_id/project_id/recall_policy/top_k/context_budget/min_sim` 和编译后的正文长度、上传、反馈旋钮。
- `RecallPolicy` 只包含五路开关、深度、RRF、pool 与 BM25 资格门；`min_sim` 是 `PolicySnapshot` 顶层字段，不再重复进 `recall_policy`。
- Go、Protobuf、JSON Schema 的字段名、类型、必填项与默认值必须由 `m3_policy_snapshot_parity` 交叉审计。
- `search_inline_text_max_chars` 默认 `0`，表示不截断，保持旧 `/v1/retrieve` 行为等价。
- 截断只有在显式 profile 配置大于 0 时发生，并返回 `text_truncated/text_sha256/fetch_handle`。

### 3.1 Tenant 迁移开关

- `[migration]` 是独立部署配置，不进入 PolicySnapshot/config_hash。
- 模式：`legacy | dual | new`；覆盖顺序 default→tenant→project→scope。
- project key 为 `tenant/project`，scope key 为 `tenant:scope`。
- `new` 模式下 qaqd legacy sync 路由失败关闭；`dual` 保留旧入口用于对拍。
- switch/rollback 通过原子更新配置并 reload；contract 只生成准入计划，不自动删除旧路由。

### 3.2 KnowledgeProfileSnapshot

- `KnowledgeProfileSnapshot` 独立于 `PolicySnapshot`，由 `internal/kprofile` 文件 Provider 编译。
- 默认 `engineering_v1`；显式未知 Profile fail closed，不静默回落。
- RequestContext 增加 `knowledge_profile_id/knowledge_profile_version/knowledge_config_hash`；新式响应 context 输出，legacy `/v1/retrieve` 保持不变。
- Profile 只做 canonical 结果的投影、可见性与信号绑定；不改变五路召回/RRF，不物化 Profile 索引。
- Go、Protobuf、JSON Schema 由 `m3_knowledge_profile_parity` 交叉审计。
- reload 先全量校验再原子发布；qaqd 只读进程的 reload 审计走 JSONL/OTel trace。

## 4. qaq-index 契约

服务名：`qaq.index.v1.IndexService`。

方法：

```text
Search
FetchEvidence
FetchDocument
GetSnapshot
ActivateSnapshot   // admin service identity only
```

`SearchRequest` 最低字段：

```text
context, query_text, query_vec, embedding_model, dimension,
policy_id, policy_version, config_hash, recall_policy, optional min_sim,
visibility, optional index_version, k, include_raw_candidates,
search_inline_text_max_chars
```

`SearchResponse`：

```text
context, index_version, policy_version, snapshot_fact_seq,
pool_size, folded, raw_candidates[], representatives[]
```

`raw_candidates` 不带正文；`representatives` 带正文和治理元数据。二者保持稳定顺序。representative 最低字段：

```text
chunk_id, entry_id, evidence_id, rank,
text, text_truncated, text_sha256, fetch_handle,
sim, rrf, bm25, matched_by[], qualified,
status, version, date, source_type,
scope, project_id, tenant_id, source_ref,
canonical_id, alias, folded_into,
conflict, conflict_with[], anchor_state
```

冻结语义：

- 五路召回、RRF、资格门、正典优先折叠、stable tie-break 保持旧实现。
- `qualified` 过滤由 qaq-index 在 representative 输出前完成；deprecated/unresolved/not-qualified 不进入 representatives。
- qaq-index 故障失败关闭，返回权威 503，不使用空结果或旧快照静默兜底。
- fetch 强制 tenant/project/org 权限，不接受裸 SourceRef 跨租户访问。
- 治理字段的来源、默认值、可见性与审计方以 `docs/GOVERNANCE-METADATA-MATRIX.md` 为准，并由 `m3_governance_metadata_parity` 自动锁定。

## 5. Citation 与 EvidenceBundle

`CitationEnvelope`：

```text
citation_id, tenant_id, project_id, entry_id, chunk_id, evidence_id,
source_ref, version, content_hash, quote_hash
```

`EvidenceBundle`：

```text
schema_version, request_id, tenant_id, project_id, policy_id,
policy_version, config_hash, index_version, evidence[], citations[],
pool_size, folded, trace_id
```

SourceRef 继续保持 `path#section~block`。resolve 优先使用 `evidence_id` 或 `entry_id + version`；裸 SourceRef 仅在当前 tenant/project 授权上下文中允许。普通 fetch 的多匹配返回 409；resolve 模式通过 `resolve_quote` 在同 path 候选上做四级重定位，`drifted/unresolved` 均返回 200 + state。稳定 evidence/entry 选择器只校验 quote，不静默更换条目。

## 6. WorkerCommand 与 job

服务名：`qaq.worker.v1.WorkerCommand`。

方法：

```text
SubmitJob
GetJob
CancelJob
FindJobByIdempotencyKey
RetryJob          // admin
RebuildIndex      // admin
RollbackSnapshot  // admin
```

`SubmitJobRequest`：

```text
context, job_type, idempotency_key, payload, wait, deadline,
optional expected_state_version/expected_entry_version/expected_seq
```

job type：

```text
ingest, feedback, regression, rollback, entry_upsert, entry_edit, upload_commit
```

幂等键作用域冻结为：

```text
(tenant_id, actor_or_service_identity, job_type, idempotency_key)
```

必须支持按上述作用域找回原 job；同键不同规范化请求返回 409。幂等命中先于版本前置条件检查。

`JobStatus`：

```text
job_id, context, job_type, status, stage, attempts, last_error,
result/result_ref, fact_seq, index_version, state_version,
created_at, updated_at, finished_at
```

状态机：

```text
created → uploading → uploaded → committed → validating →
ingesting → indexing → succeeded | failed | partial | cancelled
```

非上传 job 从 `committed` 或 `validating` 开始。ingest/entry write 只有索引 active 后才能 `succeeded`；feedback/regression/rollback 在事件与投影提交后 succeeded。transient 错误指数退避；权限/格式/校验错误不重试；超过上限进入 `failed + stage=dead_letter` 并保留诊断。

`JobStatus.state_version` 表示业务状态版本（feedback/regression/rollback），job 行修订号使用内部 `revision`，二者不得混用。同租户已提交写 job 按创建顺序串行；上传预提交状态不阻塞其他已提交写 job。执行期使用 lease owner + attempts epoch fencing 与 heartbeat 续租，失去租约的旧 owner 不得改写终态。

### 6.1 两段式上传（M3-1）

- 对外端点：`POST /v1/uploads`、`PUT /v1/uploads/{upload_id}/files/{file_id}`、`POST /v1/uploads/{upload_id}/commit`、`GET /v1/uploads/{upload_id}`。
- 对内 RPC：`CreateUploadSession`、`UploadFile`、`CommitUpload`、`GetUploadSession`。
- create 的 `Idempotency-Key` 与预留 `upload_commit` job 共用四元作用域；commit 另用 commit key，同键同 manifest 可重放。
- `UploadCommitPayload` 冻结为 `upload_id + manifest_sha256`；manifest hash 为按 `file_id` 排序后的 compact JSON 数组 SHA-256。
- M3-1 支持 `md/text`、最多 100 文件、单文件最多 32MiB；总字节上限由 `upload_max_total_bytes` 控制，默认 128MiB。
- 文件状态：`pending/uploaded/verified/failed`；会话状态与 job 状态同步。
- worker 只处理已 committed 的上传 job；索引 active 后才 succeeded；partial 必须发布已成功事实的 snapshot。
- 发布使用 index builder 同一只读事务内选定的当前租户事件水位；tenant_id/upload_id 必须通过路径分量校验。
- TTL 只限制 create/upload/commit；commit 后处理与 admin retry 不因上传窗口过期而失败。
- M3-1 只支持幂等整文件重传；Range/分片断点续传、structured 格式与物理清理尚未实现。

### 6.2 治理写 job（M3-2）

- feedback/regression/rollback 只修改 shadow 投影，不修改 entries/relations/chunks/vectors/index，`applied_to_runtime=false`。
- regression 使用严格 `qaq-gate-metrics-v2/v3` 输入与整数比较；verdict=fail 不推进状态版本，但 job 本身可 succeeded。
- rollback 只回移 scope shadow 指针，不删除事件；目标版本不存在返回 409。
- legacy 四字段 feedback 为 audit-only，不进入 scoped 状态。
- entry upsert/edit 先 embedding 后事务写事实；同锚点变化 supersede 旧版本，expected version 冲突 409。
- `job_effects` 记录已提交效果，崩溃重试优先复用效果，不重复事件/事实。

## 7. 旧同步适配

旧接口保留：`/v1/ingest`、`/v1/feedback`、`/v1/feedback/regression`、`/v1/feedback/rollback`、`/v1/entries`、`/v1/retrieve`、`/v1/resolve`。

映射要求：

- 版本冲突 → 409；
- 越权 → 403；
- 参数/格式错误 → 400；
- worker/index/embedding/fact store 不可用 → 503；
- 客户端 deadline 超时 → 504，并返回 `job_id`；
- 504 后客户端必须能用同一幂等键找回 job；
- 已收到权威 4xx/5xx 时，旧客户端不得读本地快照降级。

## 8. 存储、事件与快照

- SQLite/WAL 为事实源；worker 单写，qaqd 只读。
- qaqd 每个请求使用独立只读事务，第一次读取建立 snapshot。
- worker 使用 `BEGIN IMMEDIATE`，事实、事件、outbox、job 状态在同一事务提交。
- 事件链按 tenant：`hash = SHA256(payload || 0x1f || prev_hash)`，`prev_hash` 只在同 tenant 查找。
- 历史 internal tenant 的 ID/content_hash/SourceRef/seq/hash 不重算。
- snapshot manifest 至少包含 `tenant_id/index_version/fact_seq/schema_version/checksum/artifact_uri/created_at`。
- 发布状态：`building → artifact_written → publishing → loaded → active`；失败保留旧 active snapshot。

## 9. 可观测与审计

- 三进程暴露 `/healthz`、`/readyz`、`/metrics`。
- trace 同时写 JSONL 与 OTel；原始 query/token 不进 metrics label。
- `qaqctl` 与 admin API 复用应用服务，覆盖 doctor、verify-chain、job retry、snapshot status/rollback、config validate/reload。
- 审计工作流必须覆盖：契约、格式、静态检查、单测、竞态、权限、故障、事件链、snapshot checksum、供应链漏洞。

## 10. 验收边界

本轮先交付“契约 + 可运行三进程垂直切片 + 审计工作流”，不宣称完整召回行为等价或生产容量。完整五路召回 parity、真实 embedding、上传大文件、SSO、文档 ACL、Postgres/ANN/Kafka 均为后续独立里程碑。
