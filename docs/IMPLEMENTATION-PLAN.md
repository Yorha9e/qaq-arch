# QAQ Arch 实施计划（M1–M5）

> status: `m3_4_core_verified / m3_5_ready`
> 当前基线：`[fact]` M1/M2 与 M3-1/M3-2/M3-3/M3-4 核心切片已落地；tenant ID、schema expand、backfill/dual-read、灰度开关与 migration drill 已通过最终门禁和独立复核；治理元数据审计、Profile 接缝与生产加固仍待 M3–M4。
> 架构依据：`docs/CONTRACT-BASELINE.md`、`docs/ARCHITECTURE.md`
> 执行依据：`docs/WORKFLOW.md`、`docs/AUDIT.md`

## 1. 里程碑总览

| 里程碑 | 目标 | 硬退出条件 | 依赖 |
|---|---|---|---|
| M1 | 契约 + 可运行三进程垂直切片 | 4 个 P0 并入 schema；generate-check/build/vet/test/race/audit 通过；search → fetch → resolve → async job → status smoke 通过 | 当前工作流基线 |
| M2 | 五路召回 parity | internal golden corpus 逐字/逐序等价；shadow 差异为 0；权限与故障负例通过 | M1 契约与垂直切片 |
| M3 | 上传/治理闭环 | upload/feedback/regression/rollback/entry edit 幂等、状态机、事件链、snapshot、租户迁移、治理 Profile Phase 0/A 与回滚演练通过 | M1；M2 召回元数据契约 |
| M4 | 运维/性能与发布加固 | 三进程 health/ready/metrics、OTel+JSONL、qaqctl、备份恢复、故障演练、容量报告与供应链审计通过 | M1–M3 |
| M5 | 规模演进与 SaaS 缝隙 | 触顶证据驱动 Postgres/对象存储/消息队列/ANN/分片/多副本；迁移与回滚通过 | M4 真实指标 |

关键路径：`M1 契约 → M1 垂直切片 → M2 parity → M3-1/M3-2 写闭环 → M3-3 resolve/策略统一 → M3-4 tenant 迁移 → M3-5 治理审计 → M3-6 Profile Phase 0/A → M4 发布加固 → M5 规模演进`。M5 只在 M4 指标触顶或业务明确需要时启动。详细任务见 `docs/ROADMAP-M3-M5.md`。

## 2. M1：契约 + 垂直切片

### M1-1 契约冻结与生成入口（P0）

- 范围：`api/proto/`、`api/openapi/`、`api/schemas/`、`scripts/generate.*`。
- 任务：
  - 起草 `qaq.index.v1.IndexService` 与 `qaq.worker.v1.WorkerCommand`；
  - 起草 OpenAPI `/v1`、异步 job、错误信封、旧同步适配；
  - 起草 EvidenceBundle、CitationEnvelope、PolicySnapshot、Claims、Event、Trace JSON Schema；
  - 并入幂等作用域、正文默认不截断、旧错误映射、mTLS dev/local 四个 P0；
  - 增加根目录 `buf.yaml`、`buf.gen.yaml`（或 `api/proto/` 内等价配置）与契约测试。
- 验收：`make tools && make generate && make generate-check`；契约测试覆盖 4 个 P0；无手改生成物。
- 证据：契约 diff、评审结论、生成检查日志、契约测试报告。

### M1-2 Go module 与三进程骨架（P0）

- 范围：`go.mod`、`go.sum`、`cmd/qaqd/`、`cmd/qaq-worker/`、`cmd/qaq-index/`、`cmd/qaqctl/`、`internal/`。
- 任务：
  - 初始化 Go `1.26.11` module，建立最小依赖集；
  - 三进程支持 `--config`，启动时校验配置并暴露 `/healthz`、`/readyz`、`/metrics`；
  - 建立 gRPC client/server、mTLS/service identity、统一错误映射；
  - CI 切换到真实 Go 门禁，不再处于脚手架跳过状态。
- 验收：`make check/test/race`；三进程可启动；生产配置缺 mTLS 拒绝启动。
- 证据：构建日志、启动日志、CI 运行记录。

### M1-3 AuthN/AuthZ 与 PolicySnapshot（P0）

- 范围：`internal/auth/`、`internal/policy/`、`deploy/`。
- 任务：
  - 实现 Claims 与旧授权谓词：AllAccess/global/project/org/global_write；
  - 实现 `default → tenant → project` profile 合并与 `policy_id` 解析；
  - 请求只能选 `policy_id`，不能覆盖旋钮；
  - 实现 `insecure_dev`/local_cert/mtls 校验与显式告警；
  - 配置 validate/reload 失败保留旧配置。
- 验收：权限矩阵全过；跨租户/跨项目/跨 org/Plugin 提权负例失败关闭；`python scripts/audit_static.py` 通过。
- 证据：权限测试报告、配置校验输出、reload 审计样本。

### M1-4 SQLite/WAL、jobs/outbox 与事件链（P0）

- 范围：`internal/store/`、`internal/jobs/`、`tests/`。
- 任务：
  - FactReader 每请求独立只读事务；FactWriter 使用 `BEGIN IMMEDIATE`；
  - worker 单写；事实、事件、outbox、job 状态同事务提交；
  - job claim/lease/retry/dead letter 与幂等查找；
  - tenant 事件链公式与 internal 历史保护；
  - snapshot manifest 与发布状态机最小实现。
- 验收：`go test -race`；事件链/事务/lease/snapshot 测试通过；qaqd 无法写事实。
- 证据：事务测试、verify-chain 输出、snapshot manifest 样本。

### M1-5 三进程垂直切片（P0）

- 范围：`internal/query/`、`internal/index/`、`internal/ingest/`、`internal/plugin/`、`cmd/`。
- 任务：
  - qaqd 计算 query embedding，调用 qaq-index Search；
  - qaq-index 返回 raw candidates + representatives，完成 qualified 过滤与稳定顺序；
  - qaqd 装配 EvidenceBundle/CitationEnvelope，实现 fetch/resolve；
  - 最小 async job 链路与 `GET /v1/jobs/{job_id}` 只读查询；
  - 最小 upload_commit/ingest job 状态机，索引 active 后才 succeeded；
  - Plugin Core 薄适配与权威错误信封透传。
- 验收：smoke `search → fetch → resolve → async job → status`；504 带 job_id 且可找回；index/embedding/worker 故障不静默降级。
- 证据：E2E smoke 日志、错误信封样本、job 状态轨迹。

### M1-6 审计与演示门（P0）

- 范围：`tests/`、`docs/AUDIT.md`、CI。
- 任务：
  - 固化权限/故障/事件链/snapshot/供应链测试名前缀；
  - 输出 contract/security/fault/rollback 报告；
  - 演示门：build/vet/test/race、契约、权限、smoke、无 critical/high；
  - 记录未实现项，不宣称完整 parity 或生产容量。
- 验收：`make generate-check check test race audit` 全绿；P0/P1 finding 为 0。
- 证据：审计报告与 CI 运行记录。

### M1 退出标准

- [x] 4 个 P0 correctness 已并入 schema 并通过测试；
- [x] 三进程可编译、可启动；mTLS 配置/identity 单测通过；真实证书互联 smoke 按用户决定延后；
- [x] qaqd 只读、worker 单写、每请求 read snapshot 成立；
- [x] search/fetch/resolve/EvidenceBundle 垂直切片可运行；
- [x] async job、幂等、504 找回、read-your-writes 可运行；
- [x] 契约、权限、故障、事件链、snapshot、供应链审计通过；
- [x] 文档明确标注尚未完成 M2–M4，不把最小闭环当作生产版本。

## 3. M2：召回 parity

### M2-1 旧行为冻结与 golden corpus（P0）

- 范围：`tests/parity/`、`internal/index/`。
- 任务：
  - 固定 internal tenant 的 entries/chunks/vectors/relations/governance golden 数据；
  - 记录旧五路召回、RRF、资格门、正典优先折叠、stable tie-break 的输入输出；
  - 固定 `pool_size/folded`、raw/representatives 顺序与字段口径。
- 验收：golden fixture 可重复加载，历史 ID/content_hash/SourceRef/seq/hash 不重算。
- 证据：golden manifest、旧实现版本/配置指针。

### M2-2 五路召回与折叠实现（P0）

- 范围：`internal/index/`。
- 任务：
  - 逐路实现召回并保留路由元数据；
  - RRF 融合、资格门、qualified 过滤、正典优先与 alias 折叠；
  - 稳定 tie-break，禁止 map 随机顺序；
  - representatives 带完整治理元数据，raw candidates 不带正文。
- 验收：单测逐路覆盖；parity fixture 逐字/逐序一致。
- 证据：召回单测、diff 报告。

### M2-3 正文截断与 fetch parity（P0）

- 范围：`internal/policy/`、`internal/index/`、`internal/query/`。
- 任务：
  - 默认 `search_inline_text_max_chars=0` 保持完整正文；
  - 显式截断返回 `text_truncated/text_sha256/fetch_handle`；
  - fetch_evidence/fetch_document 分页、最大长度与权限校验；
  - CitationEnvelope resolve 与 409 ambiguous_source_ref。
- 验收：默认 profile 与旧 `/v1/retrieve` 逐字一致；截断可回查完整正文；越权失败关闭。
- 证据：parity 报告、fetch/resolve 负例。

### M2-4 Shadow 与差异收口（P0）

- 范围：`tests/shadow/`、运维脚本。
- 任务：
  - 旧 `qaq-agent` 与新链路只读并行；
  - 对比结果顺序、正文、治理元数据、CitationEnvelope、错误信封；
  -  correctness 差异阻断 canary；性能单独记录。
- 验收：shadow 差异为 0；权限/故障负例全过；差异报告审批完成。
- 证据：shadow 报告、query 集版本、观察窗口。

### M2 退出标准

- [x] 五路召回/RRF/资格门/折叠/stable tie-break 与旧实现 parity；
- [x] raw candidates 与 representatives 顺序、字段、正文策略一致；
- [x] fetch/resolve/CitationEnvelope 权限与歧义策略通过；resolve 指纹重定位留 M3；
- [x] internal golden shadow 差异为 0；
- [x] 性能数据只记录，不冒充 correctness 证据。

## 4. M3：上传 / 治理

### M3-1 上传异步闭环（P0）

- 范围：`internal/ingest/`、`internal/jobs/`、`internal/store/`、`internal/qaqd/`、`internal/worker/`、OpenAPI、Plugin Core。
- 已完成：
  - create/upload/commit/get、upload_sessions/files、checksum、manifest hash、四元幂等与 commit key；
  - `created → uploading → uploaded → committed → validating → ingesting → indexing → succeeded/failed/partial/cancelled`；
  - 未提交上传不可 claim；取消同步会话；partial 发布成功事实；admin retry 按文件进度续跑；
  - read-your-writes：snapshot active 后才 succeeded。
- 待收口：
  - Range/分片断点续传、structured 格式、artifact 物理清理。
- 验收：大文件与重复提交测试；同键不同请求 409；故障恢复后不重复业务效果。
- 证据：`docs/M3-IMPLEMENTATION-REPORT.md`、job 轨迹、幂等测试、上传 smoke。

### M3-2 Feedback / Regression / Rollback / Entry Edit（P0）

- 范围：`internal/jobs/`、`internal/store/`、`internal/feedback/`、`internal/worker/`、`internal/qaqd/`、admin API。
- 已完成：
  - 同租户写顺序、可配置 lease、指数退避、dead letter、admin retry 审计；
  - feedback shadow 投影、严格整数 regression gate、rollback 版本树、stale binding、legacy audit-only；
  - entry_upsert/entry_edit、expected version 冲突、supersede、embedding、snapshot active 后 succeeded；
  - qaqd generic jobs 与 legacy feedback/regression/rollback/entries get/search/upsert/edit 适配；
  - `jobs.state_version` 与 `revision` 分离。
- 待收口：
  - qaqctl feedback replay/gate/rollback；
  - 增量投影性能优化（当前按事件链重投影）。
- 验收：同 tenant 写顺序正确；幂等命令崩溃重试不重复；admin 负例拒绝。
- 证据：`docs/M3-2-IMPLEMENTATION-REPORT.md`、状态机/权限/故障测试、admin 审计日志。

### M3-3 Resolve 指纹与 PolicySnapshot 契约统一（P0）

- 范围：`internal/qaqd/`、`internal/index/`、`internal/policy/`、`api/proto/`、`api/schemas/`、`internal/contractaudit/`。
- 任务：
  - 移植旧 anchor 四级重定位与 quote 指纹，覆盖 resolved/drifted/unresolved；suffix 只用于 retrieve anchor_state；
  - `FetchEvidenceRequest.resolve_quote` presence 启用 index 侧重定位，普通 fetch 保持 409 歧义；
  - 统一 PolicySnapshot 的 Go、Protobuf、JSON Schema 字段/类型/必填项/默认值，`min_sim` 单源移到顶层；
  - 增加 proto↔schema↔Go 交叉审计与严格客户端响应校验；
  - 旧 config → TOML profile 兼容适配与 golden fixture。
- 验收：resolve 对拍旧实现；PolicySnapshot 三契约同构；旧配置旋钮等价。
- 证据：resolve golden、契约 diff、交叉审计报告、旧配置 fixture。

### M3-4 Tenant 迁移 expand/contract（P0）

- 范围：迁移脚本、store、tenant ID、migration flags、jobs、snapshot。
- 任务：
  - 非 internal 使用 tenant-aware v2 ID；internal 保持 v1；
  - expand 新库 schema v7，补齐 vectors/upload_files tenant 与 legacy 表；
  - 旧库物理隔离 + write freeze，只读 backfill 并记录批次/游标/校验和；
  - dual-read 逐字段、事件链与检索对拍；
  - 按 tenant/project/scope feature flag 切换与回滚；
  - contract 只生成准入计划，移除旧同步适配/旧列需单独审批。
- 验收：internal 历史 ID/hash/seq/SourceRef 不变；新租户完全隔离；每阶段有前后兼容测试。
- 证据：迁移报告、dual-read diff、回滚演练。

### M3-5 治理元数据与审计收口（P0）

- 范围：`internal/index/`、`internal/ingest/`、`internal/store/`、`internal/qaqd/`、`internal/migration/`、`cmd/qaqctl/`、`tests/`、`docs/AUDIT.md`。
- 任务：
  - canonical/alias/folded_into/conflict/conflict_with/anchor/status/version/date/source_type 全链路一致性；
  - 写操作、配置变更、admin 操作、迁移操作全部进入审计链；
  - 上传与治理专项 contract/security/fault/rollback 报告。
- 已实现：治理矩阵与 `m3_governance_metadata_parity`；ingest/entry 治理写路径；`supersedes_id`；`qaq-ops` 运维审计链；qaqd JSONL/OTel trace。
- 验收：治理负例不泄露、不误折叠；M3-5 范围 P0/P1 finding 为 0；回滚后旧路径可读、事件链完整、active snapshot 正确。
- 证据：`docs/GOVERNANCE-METADATA-MATRIX.md`、`docs/M3-5-IMPLEMENTATION-REPORT.md`、`var/migration-drill-report.json`。

### M3-6 治理 Profile 接缝（Phase 0/A，P1，已完成）

- 位置理由：依赖 M3-3 策略契约与 M3-5 审计链，同时不阻塞 M3-4 tenant 迁移。
- 范围：`internal/governance/`、`internal/toml/`、`internal/kprofile/`、`api/proto/`、`api/schemas/`、`internal/qaqd/`、`internal/contractaudit/`。
- **M3-6.1 Phase 0**：移植 `credit-v1`、signals、liveness 纯函数与转换校验，建立旧实现对拍 golden；不接入在线召回。
- **M3-6.2 Phase A1**：新增严格 TOML 子集，实现 Snapshot、编译/校验、FileProvider、原子 reload；`engineering_v1` identity，`product_ops_v1` 仅配置示例。
- **M3-6.3 Phase A2**：Protobuf/JSON Schema/Go 契约与交叉审计；RequestContext 增加 Profile 字段；qaqd 输出投影；CacheKey/trace/reload 审计/幂等哈希绑定双 Snapshot。
- 边界：不复制 canonical 存储，不改变五路召回/RRF，不物化 Profile 专属索引，不启用产运 Timeline 行为，不新增 jobs/uploads 列。
- 验收：默认 `/v1/retrieve` 与 credit golden 逐字等价；非法配置失败关闭；reload 失败保留旧版本；缓存隔离与回滚测试通过。
- 证据：`docs/M3-6-IMPLEMENTATION-REPORT.md`、governance/retrieve golden、Profile 契约审计、reload/cache/idempotency 测试。

### M3 退出标准

- [x] upload/feedback/regression/rollback/entry edit 全链路可运行；
- [x] 幂等、版本前置、lease、retry、dead letter、read-your-writes 通过；
- [x] resolve 指纹与 PolicySnapshot 三契约统一；
- [x] 治理元数据、冲突、锚点、CitationEnvelope 完整；
- [x] tenant expand/backfill/dual-read/switch/contract 与回滚演练通过；
- [x] 治理 Profile Phase 0/A 完成，默认工程 Profile parity 通过；
- [x] 旧同步适配仍只保留一个发布周期，未形成长期双写。

## 5. M4：运维 / 性能

### M4-1 可观测性与审计链（P0）

- 范围：`internal/observability/`、三进程、qaqctl。
- 任务：
  - `/healthz`、`/readyz`、`/metrics`；
  - JSONL + OTel 双 trace，request_id/trace_id/policy/config/index/knowledge-profile 贯穿；
  - QPS、p50/p95/p99、阶段耗时、CPU/RSS、backlog、WAL、cache hit、token/存储成本；
  - trace 记录 Profile ID/version/config hash；metrics labels 保持低基数，不直接放 version/hash；
  - 原始 query/token 不进 metrics label。
- 验收：OTel 故障不影响业务；trace 样本可关联 job/fact/snapshot/profile。
- 证据：metrics 清单、trace 样本、告警规则。

### M4-2 qaqctl 与配置运维（P0）

- 范围：`cmd/qaqctl/`、admin API。
- 任务：
  - doctor、verify-chain、job retry、snapshot status/rollback；
  - config validate/reload，失败保留旧配置；
  - `knowledge-profile validate/list/reload/status`，复用 Provider、权限与审计；
  - 所有 admin 操作复用应用服务、权限与审计。
- 验收：CLI 负例拒绝；操作产生审计记录；无直接改库路径。
- 证据：CLI smoke、admin 审计样本。
- 状态：M4-2a/M4-2b 已完成并验证；config/snapshot admin、异步 rollback 与证书边界见 `docs/M4-2b-IMPLEMENTATION-REPORT.md`。

### M4-3 备份恢复与故障演练（P0）

- 范围：SQLite/WAL、SnapshotStore、运维脚本。
- 任务：
  - 在线/离线备份、WAL 恢复、artifact/manifest 备份；
  - worker/index/SQLite/embedding 故障注入；
  - 事件链校验、snapshot 回滚、进程重启与 lease 回收。
- 验收：RPO/RTO 有实测记录；恢复后事件链与 active snapshot 一致。
- 证据：演练报告、恢复日志、校验输出。
- 状态：M4-3 已完成并验证；报告 `docs/M4-3-IMPLEMENTATION-REPORT.md`，runbook `docs/BACKUP-RESTORE.md`。

### M4-4 容量与性能记录（P1）

- 范围：bench、metrics、报告。
- 任务：
  - 建立 2 vCPU/4GB 实测基线；
  - 记录 QPS、p50/p95/p99、CPU/RSS、backlog、WAL、cache hit、成本；
  - 增加 Profile 投影开销、缓存隔离、默认工程 Profile 与显式 Profile 对照；
  - 分析瓶颈，先优化再决定是否引入 SLO 硬门。
- 验收：数字来自真实运行，不以最小闭环冒充基线；性能只记录与告警。
- 证据：bench 命令、环境、原始数据、分析报告。
- 状态：`deferred`（2026-12-06 用户决定）；等待真实业务场景/复赛数据后再执行。

### M4-5 发布与供应链加固（P0）

- 范围：CI、工具 pin、依赖、部署。
- 任务：
  - CI 全门禁与证据归档；
  - 新依赖审批、`go mod tidy -diff`、`go mod verify`、`govulncheck`；
  - 演示/生产两道门；生产额外安全、故障、备份、回滚、容量报告；
  - action/工具版本固定与审查。
- 验收：critical/high 漏洞为 0；生产门全部通过；回滚演练可重复。
- 证据：CI、供应链报告、发布检查表。
- 状态：`internal_demo_gate_verified`；CI/供应链/打包/演示门已完成，证据见 `docs/M4-5-IMPLEMENTATION-REPORT.md`。生产门仍 `blocked`，等待 M4-4 真实容量数据与生产证书生命周期。

### M4 退出标准

- [ ] 三进程运维端点、OTel+JSONL、qaqctl 完整；
- [ ] 备份恢复、故障注入、事件链/snapshot 回滚演练通过；
- [ ] 容量与成本报告来自真实环境；
- [ ] 供应链与生产门通过；
- [ ] 性能 SLO 是否硬化有单独决策，不静默变成当前硬门。

## 6. M5：规模演进与 SaaS 缝隙

- 范围：Postgres、对象存储、消息队列、ANN/分片/多副本、OIDC/SSO、文档 ACL/ABAC、租户管理与成本。
- 触发条件：M4 真实指标触顶或业务明确需要；不提前引入。
- 任务：
  - 存储/消息/检索后端替换保持 `FactReader/FactWriter`、`IndexBackend`、Search 契约稳定；
  - 每项基础设施具备 shadow 对拍、迁移、回滚与容量证据；
  - 多租户身份、文档 ACL、配额、审计与成本归集；
  - 高可用、灾备、冷热分层与真实 SLA。
- 验收：基础设施有触顶证据、迁移行为等价、回滚可重复、容量与成本真实。
- 详细拆解：`docs/ROADMAP-M3-M5.md` §M5。

### 6.1 可选业务扩展轨道（不阻塞 M4/M5）

- 启动条件：M4 生产基线完成，且有真实产运数据、明确业务负责人与验收集；否则保持 deferred。
- **B1 产运 Profile（Phase B）**：Business Timeline、`product_ops_v1` 信号绑定与字段投影、mini-suite + 对抗题；默认工程 Profile 仍保持 parity。
- **B2 知识抽取与多模态（Phase C）**：独立 `knowledge_extract` job、SourceAdapter/Normalizer、KnowledgeCard/TimelineEvent、asset_refs；原始资产不进入索引。
- 边界：不占用 M5 编号，不作为 M3/M4 硬门；业务要求提前时单独立项。

## 7. 未决项与下一次验证

| ID | 状态 | 优先级 | 问题 | 依赖 | 下一次验证 |
|---|---|---|---|---|---|
| O-01 | `verified` | P0 | 4 个 P0 并入 Protobuf/OpenAPI/JSON Schema | M1-1 | 已完成；`make generate-check` + contract audit |
| O-02 | `implementing` | P1 | 各 job type 终态与 read-your-writes 时点 | M1-5、M3-2 | 核心状态机与 legacy entries 已通过；待 CLI 收口 |
| O-03 | `verified` | P1 | expand/dual-read 期间旧二进制写入限制 | M3-4 | 物理隔离 + write freeze、migration drill 与独立复核通过 |
| O-04 | `verified` | P1 | 旧 config 到 TOML profile 的兼容适配 | M3-3 | 迁移 golden、全门禁与独立复核通过 |
| O-05 | `deferred` | P1 | 2 vCPU/4GB 实际容量曲线 | M4-4 | 2026-12-06 用户决定等待真实业务场景/复赛数据；真实 bench，不编造数字 |
| O-06 | `deferred` | P2 | SSO、文档 ACL、Postgres/ANN/Kafka | M5 | M4 触顶证据 + 独立里程碑评审 |
| O-07 | `captured` | P1 | 上传 Range/断点续传、structured 格式与 artifact 清理 | M3-1 | 客户端需求确认 + 上传故障/清理测试 |
| O-08 | `verified` | P1 | transient 退避、dead letter、可配置 lease | M3-2 | 核心测试与独立审查通过；运维参数 golden 后续补 |
| O-09 | `captured` | P1 | qaqctl feedback replay/gate/rollback 运维 | M3-2 | CLI smoke + 权限/审计负例 |
| O-10 | `captured` | P1 | Knowledge Profile Snapshot 与文件制 Provider | M3-6 | 先做 M3-6.1 credit/signals/liveness 移植与 golden，再做 Phase A |
| O-11 | `deferred` | P2 | 产运 Profile 与抽取/多模态启动条件 | M4 + 真实业务数据 | B1/B2 独立评审，不提前施工 |

## 8. 每个任务的完成定义

- 代码与契约在同一评审内，生成物不手改；
- 新增测试覆盖正常、负例、权限、故障与回滚；
- `make generate-check check test parity race audit` 通过；
- 文档/注释描述当前行为，不保留旧语义；
- 证据使用相对路径归档，负结果保留；
- 未完成项明确状态、优先级、依赖与下一次验证；
- 不自动提交 Git，不自动发布。
