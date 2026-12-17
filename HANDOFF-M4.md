# HANDOFF · QAQ 新架构 M4 压缩恢复索引

> generated_at：2026-12-06
> status：**M3 verified / M4-1 verified / M4-2a verified / M4-2b verified / M4-3 verified / M4-4 deferred / M4-5 internal_demo_gate_verified / production_gate_blocked**
> 用途：M4 总索引；最新压缩恢复入口为 `HANDOFF-M4-5-CLOSEOUT.md`，再按本文件 §2 展开详细文档。
> 施工目录：`qaq-arch/`
> 当前提交：`2f453d1`（M3-4 文档收口）
> 实现提交：`feb26d6`（M3-1～M3-4）
> 初始基线：`29b53bc`
> 工作树：包含完整 M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 未提交改动；未 push。

## 0. 30 秒恢复

- M1 三进程垂直切片、M2 召回/文档 parity 已完成。
- M3-1 上传、M3-2 写 job/治理、M3-3 resolve/PolicySnapshot、M3-4 tenant 迁移均已收口。
- **M3-5 治理元数据与审计收口已完成**，最终 P0=0、P1=0。
- **M3-6 Knowledge Profile Phase 0/A 已完成**，最终 P0=0、P1=0。
- **M4-1 可观测性已完成**：OTLP/HTTP + JSONL 双写、W3C trace、三进程 admin/metrics/pprof、低基数指标与采样；最终 P0=0、P1=0。
- **M4-2a 运维入口已完成**：qaqctl Knowledge Profile/job retry、qaqd admin HTTP、qaq-ops 审计、doctor 与真实 mTLS smoke；最终 P0=0、P1=0。
- **M4-2b config/snapshot 运维已完成**：config reload、异步 snapshot rollback、CLI 与证书边界；最终 P0=0、P1=0。
- **M4-3 备份恢复已完成**：active pointer、在线/离线备份、安全恢复与故障演练；最终 P0=0、P1=0。
- **M4-5 内部演示门已完成**：统一门禁、CI pin、供应链证据、交付包构建/校验与包内 smoke；最终 P0=0、P1=0。
- 最终 `generate-check/check/test/parity/smoke/smoke-mtls/migration-drill/backup-restore-drill/race/audit` 全绿；`govulncheck` 代码受影响漏洞为 0。
- M3 退出标准已满足；**M4-4 容量与性能记录已 deferred**，等待真实业务场景/复赛数据。
- 当前下一动作是**交付侧构建演示/验收物**；干净提交后再跑 CI 发布候选。
- 不是生产就绪；生产证书生命周期、真实容量数据、生产门尚未完成。

## 1. 当前状态

- Git：`master`，HEAD `2f453d1`；M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动未提交、未 push。
- M3-5 报告：`docs/M3-5-IMPLEMENTATION-REPORT.md`。
- M3-6 报告：`docs/M3-6-IMPLEMENTATION-REPORT.md`。
- M4-1 报告：`docs/M4-1-IMPLEMENTATION-REPORT.md`。
- M4-2a 报告：`docs/M4-2a-IMPLEMENTATION-REPORT.md`。
- M4-2b 报告：`docs/M4-2b-IMPLEMENTATION-REPORT.md`。
- M4-3 报告：`docs/M4-3-IMPLEMENTATION-REPORT.md`。
- M4-5 报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`。
- 发布门：`delivery/RELEASE-GATE.md`。
- 依赖基线：`docs/DEPENDENCY-POLICY.md`。
- 备份 runbook：`docs/BACKUP-RESTORE.md`。
- 证书边界：`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`。
- 详细恢复入口：`HANDOFF.md`。
- 最新压缩恢复入口：`HANDOFF-M4-5-CLOSEOUT.md`。
- 当前阶段边界：M4-5 内部演示门已验证；生产门 blocked；M4-4 deferred。

## 2. 读取顺序

1. 本文件。
2. `HANDOFF.md`（详细状态、实现地图、M4 工作包）。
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
13. `docs/ROADMAP-M3-M5.md` §M4（权威范围与验收）。
14. `docs/IMPLEMENTATION-PLAN.md` §M4。
15. `docs/CONTRACT-BASELINE.md`、`docs/GO-INTERFACES.md`、`docs/AUDIT.md`。
16. 设计基线：
   - `docs/ADR-TENANT-MIGRATION.md`
   - `docs/ADR-KNOWLEDGE-PROFILE.md`
   - `docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`

## 3. 已定架构与决策（不要重开）

- 首版单机内部服务，单组织多项目；预留 SaaS 演进缝隙。
- 三进程：`qaqd` API/Query、`qaq-worker` 唯一写者、`qaq-index` 检索；SQLite/WAL 事实源。
- 对外 HTTP/JSON + OpenAPI，对内 gRPC/Protobuf；tenant/project/org 隔离。
- PolicySnapshot 与 KnowledgeProfileSnapshot 双 Snapshot 分离；默认 `engineering_v1`。
- Profile 只做 canonical 结果的投影/可见性/信号绑定；不改变五路召回/RRF，不物化 Profile 索引。
- internal 保持 v1 ID；非 internal 使用 tenant-aware v2 ID。
- 旧库物理隔离 + write freeze；backfill 只读源库且只允许 internal。
- `[migration]` 独立于 PolicySnapshot；`new` 关闭 legacy sync；Unix SIGHUP reload，Windows 重启。
- 运维审计使用 `qaq-ops` tenant；internal 历史链不可修改。
- qaqd 只读，Profile reload 审计走 JSONL/OTel trace；worker 单写。
- alias/conflict 采用最小闭环：既有 entry 不可原地修改或清空；historical 内容不可复活。
- contract 只提供准入计划，尚未删除旧路由/旧列。

## 4. M3 已完成内容

### 4.1 治理与审计

- 治理字段矩阵与 `m3_governance_metadata_parity`。
- ingest/entry 治理写路径、version/source_type 一致性、historical 防复活、`supersedes_id`。
- `qaq-ops` 审计链覆盖生产快照、config/admin/migration；internal 链不变。
- qaqd 12 类端点与 migration reload trace。

### 4.2 Knowledge Profile

- credit-v1、selection、signals、liveness 纯函数与 194 个旧实现 golden。
- 严格 TOML 子集、kprofile Snapshot/FileProvider、稳定 config_hash、原子 reload。
- KnowledgeProfileSnapshot 契约与 `m3_knowledge_profile_parity`。
- qaqd 双 Snapshot 解析、默认 identity 投影、overlay、citation/resolve 投影。
- CacheKey、trace、reload 审计与 job 幂等哈希接缝。
- 默认 `/v1/retrieve` 与 A2 前 qaq-arch 原始响应逐字等价。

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
- worker `RecordOpsAudit/AdminGetJob`，qaq-ops 审计与业务 actor 隔离。
- doctor Profile/TLS/qaq-ops 链检查。
- 真实临时证书三进程 mTLS smoke 与 admin 401/403 负例。
- 全门禁与独立审查通过，P0=0、P1=0；报告 `docs/M4-2a-IMPLEMENTATION-REPORT.md`。

### M4-2b 运维入口（verified）

- 完整 `/v1/admin/config` GET/validate/reload 与 CLI config reload；仅 policy/knowledge_profile/migration 可热更新。
- config hash、expected-hash 并发控制、原子持久化、qaq-ops 审计与脱敏检查视图。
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

## 6. 已验证门禁

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/smoke.sh
bash scripts/smoke-mtls.sh
bash scripts/migration-drill.sh
bash scripts/backup-restore-drill.sh
bash scripts/check.sh race
bash scripts/check.sh audit
```

- `govulncheck`：代码受影响漏洞为 0。
- governance golden：194 cases 通过。
- retrieve golden：默认 `/v1/retrieve` 字节不变。
- migration drill：源库校验和不变、internal 链逐行不变、`qaq-ops` 链连续。
- backup restore drill：RPO=0 events、RTO=946ms；恢复、checksum/DB 篡改、覆盖保护、offline 确认与 fail-closed 启动均通过。
- 独立审查：M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 最终 P0=0、P1=0。

## 7. 已知边界

- M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动未提交；未得到明确指令前不 commit/push。
- admin HTTP Profile/config reload 已写 qaq-ops；SIGHUP config reload 仍只走 trace。
- SIGHUP 会重读磁盘 config 并重建 policy/knowledge_profile/migration；不可热更新字段变化时拒绝。
- policy/profile provider 在发布前完整重建并原子切换；knowledge-profile reload 不会重读磁盘整份 config。
- Profile 身份不落 jobs/uploads 列；旧 job 哈希算法升级可能需要兼容处理。
- legacy `/v1/retrieve` 保持字节不变且不投影；启用租户 overlay 前需明确治理策略。
- product_ops_v1 仅配置示例；Timeline 信号、产运字段运行时、抽取与多模态未启用。
- Trust/Fuse、ApplyHumanLabel manifest Normalize、pipeline gate 阈值未移植。
- M3-1 不支持 Range/分片断点续传；上传格式仅 `md/text`；artifact 物理清理未实现。
- qaqctl feedback replay/gate/rollback 尚未实现。
- M4-1/M4-2a/M4-2b/M4-3/M4-5 内部演示门已完成；M4-4 已 deferred，admin metrics/pprof 仅 loopback，远程 scrape 鉴权、生产证书生命周期、真实容量数据、生产门未做。
- 交付包 manifest 仅自洽校验，未提供密码学签名或带外可信摘要。
- 备份为全量复制，暂无增量/保留策略；restore 为单文件级原子性；offline/restore 停服确认是 operator 契约。
- qaq-index 的 WAL 只读连接仍需 DB 目录的 `-shm` 写权限；单个 orphan pointer 会使 index 整体失败关闭。
- 旧绝对 artifact URI 需同路径恢复；Windows junction/reparse point 诊断仍为 accepted P2。
- config GET 是脱敏检查视图，不可直接回灌；snapshot history 无分页，`in_progress` 恒为 `null`。
- CLI list 读取磁盘、admin list 读取 active Provider；validate base hash 与 reload overlay hash 的边界已记录。
- HTTP 指标暂不覆盖 401/403 与 legacy 路由；JSONL 同步写吞吐待 M4-4 真实数据到位后实测。
- contract 尚未执行；旧同步适配仍保留一个发布周期。

## 8. 审计指针

- 初始基线：`29b53bc feat: land M1 vertical slice and M2 recall parity`
- M3-4 实现：`feb26d6 feat: land M3-4 tenant migration and rollout controls`
- 文档收口：`2f453d1 docs: checkpoint M3-4 completion and M3-5 handoff`
- M3-5 报告：`docs/M3-5-IMPLEMENTATION-REPORT.md`
- M3-6 报告：`docs/M3-6-IMPLEMENTATION-REPORT.md`
- M4-1 报告：`docs/M4-1-IMPLEMENTATION-REPORT.md`
- M4-2a 报告：`docs/M4-2a-IMPLEMENTATION-REPORT.md`
- M4-2b 报告：`docs/M4-2b-IMPLEMENTATION-REPORT.md`
- M4-3 报告：`docs/M4-3-IMPLEMENTATION-REPORT.md`
- M4-5 报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`
- 发布门：`delivery/RELEASE-GATE.md`
- 依赖基线：`docs/DEPENDENCY-POLICY.md`
- 发布门证据：`var/release-gate-report.json`、`var/release-evidence/`
- 备份 runbook：`docs/BACKUP-RESTORE.md`
- 证书边界：`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`
- Tenant ADR：`docs/ADR-TENANT-MIGRATION.md`
- Knowledge Profile ADR：`docs/ADR-KNOWLEDGE-PROFILE.md`
- 路线：`docs/ROADMAP-M3-M5.md`
- 总计划：`docs/IMPLEMENTATION-PLAN.md`
- 迁移演练：`scripts/migration-drill.sh`、`var/migration-drill-report.json`
- 备份演练：`scripts/backup-restore-drill.sh`、`var/backup-restore-drill-report.json`

## 9. 压缩后动作

1. 先读 `HANDOFF-M4-5-CLOSEOUT.md`，再读本文件与 `HANDOFF.md`。
2. 运行 `git status --short --branch` 和 `git log -3 --oneline`，确认 HEAD 为 `2f453d1` 且 M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动仍在工作树。
3. 需要复验时运行 §6 门禁；当前 M4-5 内部演示门已通过。
4. 推进交付侧演示/验收物；M4-4 保持 deferred，生产门保持 blocked。
5. 未得到明确指令前，不扩大基础设施范围、不自动 commit/push、不修改 `qaq-agent/` 或其他 session 文档。
