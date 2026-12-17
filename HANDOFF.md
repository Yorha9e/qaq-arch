# HANDOFF · QAQ 新架构 M4 入口

> session：架构实现 session
> generated_at：2026-12-06
> status：**M3 verified / M4-1 verified / M4-2a verified / M4-2b verified / M4-3 verified / M4-4 deferred / M4-5 internal_demo_gate_verified / production_gate_blocked**
> 用途：详细恢复入口；压缩后优先读 `HANDOFF-M4-5-CLOSEOUT.md`，再按本文件 §2 展开。
> 施工目录：`qaq-arch/`
> 基线目录：`../qaq-agent/`（保持不变）
> Git：`master`，HEAD `2f453d1`；M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动在工作树，未 commit、未 push。

## 0. 30 秒恢复

- M1 三进程垂直切片与 M2 召回/文档 parity 已完成；M3-1～M3-4 已提交到 `feb26d6`。
- M3-5 治理元数据与审计收口已完成，最终 P0=0、P1=0。
- M3-6 Knowledge Profile Phase 0/A 已完成，最终 P0=0、P1=0。
- M4-1 可观测性已完成，最终 P0=0、P1=0；OTLP/JSONL、W3C trace、admin/metrics/pprof 与采样均已验证。
- M4-2a 运维入口已完成，最终 P0=0、P1=0；qaqctl/admin HTTP、qaq-ops 审计、doctor 与真实 mTLS smoke 均已验证。
- M4-2b config/snapshot 运维已完成，最终 P0=0、P1=0；config reload、异步 snapshot rollback、CLI 与证书边界均已验证。
- M4-3 备份恢复已完成，最终 P0=0、P1=0；active pointer、在线/离线备份、安全恢复与故障演练均已验证。
- M4-5 内部演示门已完成，最终 P0=0、P1=0；统一门禁、CI pin、供应链证据、交付包构建/校验与包内 smoke 均已验证。
- 最终 `generate-check/check/test/parity/smoke/smoke-mtls/migration-drill/backup-restore-drill/race/audit` 全部通过；`govulncheck` 代码受影响漏洞为 0。
- M3 退出标准已满足；**M4-4 容量与性能记录已 deferred**，等待真实业务场景/复赛数据。
- 当前下一动作是**交付侧构建演示/验收物**；干净提交后再跑 CI 发布候选。
- 最近证据见 `docs/M4-5-IMPLEMENTATION-REPORT.md`；治理与 Profile 口径见 `docs/GOVERNANCE-METADATA-MATRIX.md`、`docs/ADR-KNOWLEDGE-PROFILE.md`。
- 生产证书生命周期、真实容量数据与生产门尚未完成；备份恢复与内部演示门已完成。
- 不修改 `qaq-agent/` 生产代码、配置、历史结果，也不修改其他 session 的 handoff/过程文档。

## 1. 压缩后先确认这 6 件事

1. 当前是否已进入 M4？——**是，M4-5 内部演示门已验证；M4-4 deferred，生产门 blocked**。
2. M3-1～M3-6 核心是否已验证？——**是**；M3-5/M3-6 证据见对应实施报告。
3. 是否可以宣称生产就绪？——**不可以**；M4 未完成，真实容量与生产证书生命周期仍缺失。
4. 是否需要重跑历史 benchmark？——**不需要**；M2/M3 golden 已通过，M4-4 等待真实业务数据后再补容量基线。
5. 当前 Profile 与 Policy 是否分离？——**是**；RequestContext、trace、CacheKey 与幂等接缝已绑定双 Snapshot。
6. 是否自动提交或 push？——**不要**；除非用户明确要求。

## 2. 读取顺序

1. 本文件。
2. `README.md`（当前能力、快速开始、验证状态）。
3. `docs/M4-5-IMPLEMENTATION-REPORT.md`（最近阶段证据、纠偏与剩余边界）。
4. `delivery/RELEASE-GATE.md`（演示门/生产门检查表）。
5. `docs/DEPENDENCY-POLICY.md`（依赖审批与供应链基线）。
6. `docs/M4-3-IMPLEMENTATION-REPORT.md`（备份恢复证据）。
7. `docs/BACKUP-RESTORE.md`（备份恢复 operator runbook）。
8. `docs/M4-2b-IMPLEMENTATION-REPORT.md`（config/snapshot 证据）。
9. `docs/M4-2a-IMPLEMENTATION-REPORT.md`（运维入口证据）。
10. `docs/M4-1-IMPLEMENTATION-REPORT.md`（可观测性证据与剩余 P2）。
11. `docs/M3-6-IMPLEMENTATION-REPORT.md`（Knowledge Profile 证据与剩余 P2）。
12. `docs/M3-5-IMPLEMENTATION-REPORT.md`（治理与审计证据）。
13. `docs/ROADMAP-M3-M5.md` §M4（权威阶段范围与验收）。
14. `docs/IMPLEMENTATION-PLAN.md` §M4。
15. `docs/CONTRACT-BASELINE.md`、`docs/GO-INTERFACES.md`、`docs/AUDIT.md`。
16. `docs/ADR-TENANT-MIGRATION.md`、`docs/ADR-KNOWLEDGE-PROFILE.md`、`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。

## 3. 已定架构（不要重新打开）

- 首版单机内部服务，单组织多项目；预留 SaaS 演进缝隙。
- 三进程：`qaqd` API/Query、`qaq-worker` 写入/构建、`qaq-index` 检索；同机、可拆机。
- SQLite/WAL 事实源；worker 单写，qaqd 只读。
- 对外 HTTP/JSON + OpenAPI，`/v1 + schema_version`；对内 gRPC/Protobuf。
- tenant/project/scope 隔离；SourceRef + CitationEnvelope。
- 新写路径异步 job；旧 `/v1` 同步接口保留一个发布周期。
- qaqd 计算 query embedding；qaq-index 返回 raw pool + folded representatives。
- PolicySnapshot 与 KnowledgeProfileSnapshot 独立；默认 `engineering_v1` identity。
- Profile 只做 canonical 结果的投影/可见性/信号绑定；不改变五路召回/RRF，不物化 Profile 索引。
- 版本化 TOML profile，default→tenant→project，原子热更新；请求只能选 ID。
- 用户静态 Bearer/Claims；服务间 mTLS + service identity；生产强制 mTLS。
- OTel + `/metrics` + qaqctl/admin + JSONL trace。
- 行为等价、契约、权限、故障、回滚是硬门；性能只记录与告警。

## 4. 当前实现地图

- 契约：`api/proto/`、`api/gen/go/`、`api/openapi/openapi.json`、`api/schemas/`。
- 进程：`cmd/qaqd`、`cmd/qaq-worker`、`cmd/qaq-index`、`cmd/qaqctl`。
- 共享层：`internal/apierr`、`identity`、`config`、`policy`、`kprofile`、`governance`、`toml`、`anchor`、`tenant`、`migration`、`migrationflag`、`transport`、`observability`、`plugin`、`upload`、`feedback`。
- 存储/任务：`internal/store`、`internal/jobs`、`internal/worker`。
- 检索/文档：`internal/index`、`internal/indexserver`、`internal/ingest`。
- HTTP 适配：`internal/qaqd`。
- 审计：`internal/store/audit.go`、`internal/contractaudit`、`internal/qaqd/trace.go`、`internal/qaqd/profile_reload.go`、`scripts/audit_static.py`、`docs/AUDIT.md`。
- Parity：`tests/parity/`、`scripts/export-legacy-golden.sh`、`scripts/parity.sh`。

M4 直接相关位置：

- `internal/observability/`、`internal/metricssample/`：OTLP/JSONL、指标、admin/pprof、进程与存储采样。
- `internal/qaqd/admin.go`、`internal/qaqd/config_reload.go`、`internal/qaqd/snapshot_admin.go`：admin HTTP、config/snapshot、qaq-ops 审计。
- `internal/worker/snapshot.go`、`internal/worker/runner.go`：manifest 历史、异步 snapshot rollback、active pointer 发布与幂等执行。
- `internal/store/active_snapshot.go`、`internal/indexserver/server.go`、`cmd/qaq-index`：durable active pointer 与启动恢复。
- `internal/backup/`、`cmd/qaqctl/backup.go`：在线/离线备份、verify、安全恢复。
- `cmd/qaqd`、`cmd/qaq-worker`、`cmd/qaq-index`：admin listener 与真实 mTLS smoke 已接入；生产证书生命周期边界已文档化。
- `cmd/qaqctl/`：Knowledge Profile、job retry、doctor、config reload、snapshot status/rollback、backup create/verify/restore 已接入。
- `scripts/`：migration/backup-restore 故障演练、容量基线、证书 smoke。

## 5. M4 工作包

### M4-1 可观测性（verified）

- OTLP/HTTP `v1.47.0` + JSONL 双写；权威 trace ID 冻结，client trace ID 隔离为 `client_trace_id`。
- 三进程 loopback admin `/healthz`、`/readyz`、`/metrics`；pprof 默认关闭。
- HTTP/gRPC/job stage 延迟、CPU/RSS、backlog、WAL、storage bytes、cache hit、embedding token。
- trace schema 与 emitter 对齐，代表性记录通过 JSON Schema 校验。
- 全门禁与独立审查通过，P0=0、P1=0；报告 `docs/M4-1-IMPLEMENTATION-REPORT.md`。

### M4-2a 运维入口（verified）

- qaqctl Knowledge Profile validate/list/status/reload、job retry。
- qaqd admin HTTP Knowledge Profile/job read/retry，Bearer + admin scope + tenant/project 隔离。
- worker `RecordOpsAudit/AdminGetJob`、qaq-ops 审计与业务 actor 隔离。
- doctor Profile/TLS/qaq-ops 链检查。
- 真实临时证书三进程 mTLS smoke 与 admin 401/403 负例。
- 全门禁与独立审查通过，P0=0、P1=0；报告 `docs/M4-2a-IMPLEMENTATION-REPORT.md`。

### M4-2b 运维入口（verified）

- 完整 `/v1/admin/config` GET/validate/reload 与 CLI config reload；仅 policy/knowledge_profile/migration 可热更新。
- config hash、expected-hash 并发控制、原子持久化、qaq-ops 审计、脱敏检查视图。
- admin snapshot status/rollback HTTP API；异步 `snapshot_rollback` job、幂等重试、AllAccess 跨租户轮询。
- 生产证书签发、轮换、吊销与秘密管理边界文档；未实现生命周期能力。
- 全门禁与独立审查复验通过，P0=0、P1=0；报告 `docs/M4-2b-IMPLEMENTATION-REPORT.md`。

### M4-3 备份恢复与故障演练（verified）

- schema v8 `active_snapshots` 权威 pointer；worker 发布前落库，qaq-index 启动只读恢复。
- SQLite/WAL 在线/离线备份，snapshot/upload artifact 全量文件束。
- verify 校验路径、checksum、SQLite integrity、active pointer 与全部 artifact 引用。
- restore 默认拒绝覆盖；替换既有 DB 需 `--force --confirm-stopped`。
- worker/index/SQLite/embedding 故障注入、lease 回收、进程重启与事件链/snapshot 恢复演练。
- 实测 RPO=0 events、RTO=946ms；报告 `docs/M4-3-IMPLEMENTATION-REPORT.md`、runbook `docs/BACKUP-RESTORE.md`。
- 全门禁与独立审查复验通过，P0=0、P1=0。

### M4-4 容量与性能记录（deferred）

- 2026-12-06 用户决定：等待真实业务场景/复赛数据后再做。
- 不以合成数据补写容量结论；真实容量数据到位前，M4-5 生产门不能关闭。
- 后续范围仍包括 2 vCPU/4GB 真实基线，以及上传、ingest、索引发布、查询、fetch/resolve 的吞吐与尾延迟。
- 反馈投影 O(chain) 与 backfill 增量优化只按证据驱动。

### M4-5 发布与供应链加固（internal_demo_gate_verified）

- 统一演示门、CI action SHA pin、供应链证据与依赖审批基线已完成。
- 四二进制交付包支持 manifest 自洽校验与包内 smoke；最终包 `--verify` 通过。
- 23 个门禁命令退出码为 0（含 Plugin 门禁）；Python 单测 53 passed / 3 skipped；独立审查 P0=0、P1=0。
- 生产门仍 `blocked`：等待真实容量数据、生产证书生命周期与干净提交上的 CI 发布候选。

## 6. 建议第一刀

1. M4-1/M4-2a/M4-2b/M4-3/M4-5 已完成，不重开可观测性、运维入口、备份恢复与内部演示门。
2. 交付侧复用 `delivery/` 资产，补演示语料、验收报告与安装/升级/回滚手册。
3. 用户明确后再 commit/push，并在干净提交上跑 CI 发布候选。
4. M4-4 保持 deferred；真实业务数据到位后再评估生产门与 M5。

## 7. M3 已冻结决策（不要重开）

- quote 指纹与 resolve 四级重定位语义保持 M3-3。
- PolicySnapshot 扁平 canonical；`min_sim` 单源在顶层。
- internal 保持 v1 ID；非 internal 使用 tenant-aware v2 ID。
- 旧库物理隔离 + write freeze；迁移工具只读源库；backfill 只允许 internal。
- `[migration]` 独立于 PolicySnapshot；`new` 关闭 legacy sync；Unix SIGHUP reload，Windows 重启。
- alias/conflict 最小闭环：既有 entry 不可原地修改或清空；historical 内容不可复活。
- `expected_entry_version`：ingest 比文档 active/pending 最大版本，entry 写比目标锚点当前版本。
- 运维审计使用 `qaq-ops` tenant；internal 历史事件链不可修改。
- KnowledgeProfileSnapshot 独立于 PolicySnapshot，不得合并。
- 默认 `engineering_v1` 下 `/v1/retrieve` 与 A2 前 qaq-arch 原始响应逐字等价。
- qaqd 不直接写 SQLite；admin HTTP 审计通过 worker 写 qaq-ops，SIGHUP reload 仍走 trace；worker 单写。

## 8. 已验证基线

以下命令在 M4-3 工作树实际执行并通过：

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/check.sh race
bash scripts/check.sh audit
bash scripts/smoke.sh
bash scripts/smoke-mtls.sh
bash scripts/migration-drill.sh
bash scripts/backup-restore-drill.sh
```

结果：

- Protobuf/OpenAPI/JSON Schema 生成与审计：通过。
- build/vet/test/parity/race：通过。
- `go mod tidy -diff`、`go mod verify`：通过。
- `govulncheck`：代码受影响漏洞为 0。
- governance golden：194 cases 通过。
- retrieve golden：默认 `/v1/retrieve` 字节不变。
- smoke：治理字段、默认/显式 Profile、trace、admin metrics/pprof、生产快照审计通过。
- mTLS smoke：真实三进程互联、admin job/Profile/config/snapshot、CLI config/snapshot、stale hash/immutable/missing-target 负例、qaq-ops 链、doctor、admin 401/403 通过。
- migration drill：源库校验和不变、internal 链逐行不变、`qaq-ops` 链连续。
- backup restore drill：RPO=0 events、RTO=946ms；恢复后 Search/Fetch/Resolve、事件链、active snapshot 与 integrity 一致，损坏/覆盖/确认负例均失败关闭。
- 独立审查：M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 最终 P0=0、P1=0。

## 9. 明确边界（不要越界宣称）

- M3、M4-1、M4-2a、M4-2b、M4-3 与 M4-5 内部演示门已完成，但 M4 未完成，不能宣称生产就绪。
- M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动未提交；未 push。
- admin HTTP Profile/config reload 已写 qaq-ops；SIGHUP config reload 仍只走 trace。
- SIGHUP 会重读磁盘 config 并重建 policy/knowledge_profile/migration；不可热更新字段变化时拒绝。
- policy/profile provider 在发布前完整重建并原子切换；knowledge-profile reload 不会重读磁盘整份 config。
- Profile 身份不落 jobs/uploads 列；旧 job 哈希算法升级可能需要兼容处理。
- legacy `/v1/retrieve` 保持字节不变且不投影；启用租户 overlay 前需明确治理策略。
- product_ops_v1 仅配置示例；Timeline 信号、产运字段运行时、抽取与多模态未启用。
- Trust/Fuse、ApplyHumanLabel manifest Normalize、pipeline gate 阈值未移植。
- M3-1 不支持 Range/分片断点续传；上传格式仅 `md/text`；artifact 物理清理未实现。
- qaqctl feedback replay/gate/rollback 尚未实现。
- 反馈投影当前按事件链重投影，O(chain)。
- M4-1/M4-2a/M4-2b/M4-3/M4-5 内部演示门已完成；M4-4 已 deferred，admin metrics/pprof 仅 loopback，生产证书生命周期、真实容量数据、生产门未做。
- 交付包 manifest 仅自洽校验，未提供密码学签名或带外可信摘要。
- 备份为全量复制，暂无增量/保留策略；restore 为单文件级原子性；offline/restore 停服确认是 operator 契约。
- 旧绝对 artifact URI 的 DB 仍需恢复到原路径；Windows junction/reparse point 诊断仍为 accepted P2。
- config GET 是脱敏检查视图，不可直接回灌；reload 需完整未脱敏 TOML。
- snapshot history 无分页；`in_progress` 恒为 `null`；同步 `RollbackSnapshot` RPC 保留为兼容路径。
- CLI list 读取磁盘、admin list 读取 active Provider；validate base hash 与 reload overlay hash 的边界已记录。
- HTTP 指标暂不覆盖 401/403 与 legacy 路由；JSONL 同步写吞吐待 M4-4 真实数据到位后实测。
- 未实现 SSO、文档 ACL、ABAC、Postgres、ANN、Kafka、Kubernetes。

## 10. 不要做

- 不要把 M3 完成表述为生产就绪。
- 不要重新打开已定架构/接口方向；新问题另开未决项。
- 不要修改 `../qaq-agent/` 生产默认配置、prompt、credit、动作层或历史 results。
- 不要修改其他 session 的 handoff、过程文档或结果归档。
- 不要在 M4 提前引入 Postgres/Kafka/Kubernetes/外部向量库，除非有触顶证据与单独审批。
- 不要绕过契约、权限、故障、事件链、snapshot、供应链硬门。
- 不要自动提交或 push。

## 11. 审计指针

- 初始基线：`29b53bc feat: land M1 vertical slice and M2 recall parity`。
- M3-4 实现：`feb26d6 feat: land M3-4 tenant migration and rollout controls`。
- 文档收口：`2f453d1 docs: checkpoint M3-4 completion and M3-5 handoff`。
- M3-5 报告：`docs/M3-5-IMPLEMENTATION-REPORT.md`。
- M3-6 报告：`docs/M3-6-IMPLEMENTATION-REPORT.md`。
- M4-1 报告：`docs/M4-1-IMPLEMENTATION-REPORT.md`。
- M4-2a 报告：`docs/M4-2a-IMPLEMENTATION-REPORT.md`。
- M4-2b 报告：`docs/M4-2b-IMPLEMENTATION-REPORT.md`。
- M4-3 报告：`docs/M4-3-IMPLEMENTATION-REPORT.md`。
- M4-5 报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`。
- 发布门：`delivery/RELEASE-GATE.md`。
- 依赖基线：`docs/DEPENDENCY-POLICY.md`。
- 发布门证据：`var/release-gate-report.json`、`var/release-evidence/`。
- 备份 runbook：`docs/BACKUP-RESTORE.md`。
- 证书边界：`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`。
- Tenant ADR：`docs/ADR-TENANT-MIGRATION.md`。
- Knowledge Profile ADR：`docs/ADR-KNOWLEDGE-PROFILE.md`。
- M3–M5 路线：`docs/ROADMAP-M3-M5.md`。
- 总实施计划：`docs/IMPLEMENTATION-PLAN.md`。
- 接口冻结审批：`ho_ac284f23ad76` → `arch-review/2026-12-05-interface-freeze`。
- 协作流程 skill：`../.agents/skills/handoff-review-loop/SKILL.md`。

## 12. 压缩后读回动作

1. 先读 `HANDOFF-M4-5-CLOSEOUT.md`，再读本文件、`README.md` 与 `docs/M4-5-IMPLEMENTATION-REPORT.md`。
2. 运行 `git status --short --branch`，确认 HEAD 为 `2f453d1` 且 M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动仍在工作树。
3. 需要复验时运行 §8 门禁；当前 M4-5 内部演示门已通过。
4. 推进交付侧演示/验收物；M4-4 保持 deferred，生产门保持 blocked。
5. 未得到用户明确指令前，不扩大基础设施范围、不发送新 handoff、不修改其他 session 文档。
