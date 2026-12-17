# HANDOFF · QAQ 新架构 M4-2B/M4-3 历史索引

> generated_at：2026-12-06
> status：**历史快照：M4-3 verified / M4-4 deferred / M4-5 next（当时）**
> 用途：**历史索引**，保留 M4-2b/M4-3 的恢复上下文；当前状态与最新压缩恢复入口见 `HANDOFF-M4-5-CLOSEOUT.md`。
> 施工目录：`qaq-arch/`
> 当前提交：`2f453d1`（M3-4 文档收口）
> 实现提交：`feb26d6`（M3-1～M3-4）
> 初始基线：`29b53bc`
> 工作树：包含完整 M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3 未提交改动；未 push。

## 0. 30 秒恢复

- M1 三进程垂直切片、M2 召回/文档 parity 已完成。
- M3-1～M3-6 已收口；M3-5/M3-6 最终 P0=0、P1=0。
- **M4-1 可观测性已完成**：OTLP/HTTP + JSONL 双写、W3C trace、三进程 admin/metrics/pprof、低基数指标与采样。
- **M4-2a 运维入口已完成**：Knowledge Profile/job admin、qaq-ops 审计、doctor 与真实 mTLS smoke。
- **M4-2b config/snapshot 运维已完成**：config GET/validate/reload、异步 snapshot rollback、CLI、脱敏与证书边界文档。
- **M4-3 备份恢复已完成**：schema v8 active pointer、index 启动恢复、在线/离线备份、verify/restore、故障演练与 RPO/RTO。
- M4-3 最终全门禁通过；备份演练实测 RPO=0 events、RTO=946ms；独立审查复验 P0=0、P1=0。
- M4-4 容量与性能记录按用户决定 `deferred`，等待真实业务场景/复赛数据。
- 当前下一刀是 **M4-5：发布与供应链加固**；先做 CI/供应链/打包/演示门，生产门等待真实容量数据与生产证书生命周期。
- 不是生产就绪；生产证书生命周期、真实容量数据、发布门尚未完成。

## 1. 当前状态

- Git：`master`，HEAD `2f453d1`；M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3 改动未提交、未 push。
- 最近报告：`docs/M4-3-IMPLEMENTATION-REPORT.md`。
- 详细恢复入口：`HANDOFF.md`。
- M4 总索引：`HANDOFF-M4.md`。
- 下一阶段边界：M4-5；M4-4 deferred。

## 2. 读取顺序

1. 本文件。
2. `HANDOFF.md`（详细状态、实现地图、M4 工作包）。
3. `docs/M4-3-IMPLEMENTATION-REPORT.md`（最近证据、纠偏与剩余 P2）。
4. `docs/BACKUP-RESTORE.md`（备份恢复 operator runbook）。
5. `docs/M4-2b-IMPLEMENTATION-REPORT.md`（config/snapshot 证据）。
6. `docs/M4-2a-IMPLEMENTATION-REPORT.md`（运维入口证据）。
7. `docs/M4-1-IMPLEMENTATION-REPORT.md`（可观测性证据）。
8. `docs/ROADMAP-M3-M5.md` §M4（权威范围与验收）。
9. `docs/IMPLEMENTATION-PLAN.md` §M4。
10. `docs/CONTRACT-BASELINE.md`、`docs/GO-INTERFACES.md`、`docs/AUDIT.md`。
11. `docs/ADR-TENANT-MIGRATION.md`、`docs/ADR-KNOWLEDGE-PROFILE.md`、`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。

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
- qaqd 不直接写 SQLite；admin HTTP 审计通过 worker 写 qaq-ops；worker 单写。
- admin HTTP 位于 loopback admin listener，但仍要求 Bearer + `admin:read/admin:write`；global config 还要求 `AllAccess`。
- 默认 `/v1/retrieve` 必须继续通过 golden，业务响应不变。
- schema v8 `active_snapshots` 是 index 重启恢复的权威 pointer；qaq-index 启动只读加载，损坏失败关闭。
- snapshot/upload artifact URI 使用相对路径；备份 bundle 可在新路径恢复。

## 4. M4-3 已完成内容

### 4.1 Active Snapshot 持久化

- 新增 `active_snapshots` 表与 `SetActiveSnapshot/GetActiveSnapshot/ListActiveSnapshots`。
- worker 在 index 激活成功后先写 pointer，再写 completed 审计；pointer 失败时 job 不成功。
- qaq-index 启动对缺失 DB/pre-v8 做有界等待，再以只读方式恢复 active snapshots。
- pointer/manifest 不一致或 orphan 返回明确租户错误；备份与运行时执行同一不变量。

### 4.2 Backup Bundle

- `qaqctl backup create --mode online|offline`
- `qaqctl backup verify --backup DIR`
- `qaqctl backup restore --backup DIR --database PATH --snapshot-root PATH --upload-root PATH [--force] [--confirm-stopped]`
- bundle 包含 `manifest.json`、`qaq.db`、`snapshots/`、`uploads/`。
- online 使用 `VACUUM INTO`；offline 要求 `--confirm-stopped`。
- verify 校验路径、size、SHA-256、SQLite integrity、active pointer、全部 snapshot manifest 与 upload artifact 引用。
- restore 先 verify，默认拒绝覆盖；替换既有 DB 需 `--force --confirm-stopped`，可清理该 DB 的陈旧 sidecar。
- bundle 与恢复后 DB 均为 WAL mode。

### 4.3 故障演练

- `scripts/backup-restore-drill.sh` 覆盖在线备份、index 重启、异路径恢复、Search/Fetch/Resolve、事件链、checksum/DB 同长度篡改、覆盖保护、offline 确认与 fail-closed 启动。
- Go 测试覆盖 pointer 写失败、lease 过期回收、embedding 失败不发布、snapshot/upload artifact 物理 containment。
- 实测报告：`var/backup-restore-drill-report.json`，RPO=0 events、RTO=946ms。

## 5. 当前阶段边界

### 5.1 M4-4 容量与性能记录（deferred）

- 2026-12-06 用户决定：先不做，等待真实业务场景/复赛数据。
- 不以合成数据补写容量结论；M4-5 生产门在该项完成前不能关闭。

### 5.2 M4-5 发布与供应链（next）

- CI 全门禁与证据归档。
- action/工具版本 pin、依赖审批、`go mod tidy -diff`、`go mod verify`、`govulncheck`。
- 四二进制打包、部署包、演示包与验收报告模板。
- 演示门可先完成；生产门还需真实容量数据与生产证书生命周期。

## 6. 建议第一刀

1. 固定 CI/交付产物清单与可重复构建入口。
2. 补 action/工具版本、依赖审批与供应链证据归档。
3. 构建四二进制部署包与配置/证书占位模板。
4. 整理演示门与生产门检查表；生产门明确等待 M4-4 真实数据。

## 7. 已验证门禁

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
python scripts/audit_static.py
go test ./... -count=1
go vet ./...
```

- `govulncheck`：代码受影响漏洞为 0。
- 默认 `/v1/retrieve` golden 不变。
- 独立审查：M4-3 首轮 P0=0、P1=1，修复后复验 P0=0、P1=0。

## 8. 已知边界

- M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3 改动未提交；未得到明确指令前不 commit/push。
- 备份为全量复制，暂无增量、保留策略或对象存储。
- restore 为单文件级原子性，不是跨 DB/artifacts 的多文件事务。
- offline backup 与 restore `--confirm-stopped` 是 operator 契约，工具无法可靠判断所有进程已停。
- 旧版本 DB 若保存绝对 artifact URI，运行时仍需恢复到原路径；M4-3 起新写入使用相对 URI。
- Windows junction/reparse point 在 snapshot root 中仍可能得到不直观诊断，当前失败关闭。
- snapshot history 无分页；`in_progress` 恒为 `null`。
- qaq-ops actor 正则比 token subject 校验严格；含 `@` 等字符 subject 可能收到 `actor is invalid`。
- 同步 `RollbackSnapshot` RPC 保留为兼容路径；admin HTTP/新 CLI 走异步 job。
- 生产证书生命周期、真实容量数据、发布门未完成，不能宣称生产就绪。

## 9. 审计指针

- 初始基线：`29b53bc feat: land M1 vertical slice and M2 recall parity`
- M3-4 实现：`feb26d6 feat: land M3-4 tenant migration and rollout controls`
- 文档收口：`2f453d1 docs: checkpoint M3-4 completion and M3-5 handoff`
- M3-5 报告：`docs/M3-5-IMPLEMENTATION-REPORT.md`
- M3-6 报告：`docs/M3-6-IMPLEMENTATION-REPORT.md`
- M4-1 报告：`docs/M4-1-IMPLEMENTATION-REPORT.md`
- M4-2a 报告：`docs/M4-2a-IMPLEMENTATION-REPORT.md`
- M4-2b 报告：`docs/M4-2b-IMPLEMENTATION-REPORT.md`
- M4-3 报告：`docs/M4-3-IMPLEMENTATION-REPORT.md`
- 备份 runbook：`docs/BACKUP-RESTORE.md`
- 证书边界：`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`
- Tenant ADR：`docs/ADR-TENANT-MIGRATION.md`
- Knowledge Profile ADR：`docs/ADR-KNOWLEDGE-PROFILE.md`
- 路线：`docs/ROADMAP-M3-M5.md`
- 总计划：`docs/IMPLEMENTATION-PLAN.md`
- mTLS smoke：`scripts/smoke-mtls.sh`
- 备份演练：`scripts/backup-restore-drill.sh`

## 10. 压缩后动作

1. 先读本文件与 `HANDOFF.md`。
2. 运行 `git status --short --branch` 和 `git log -3 --oneline`，确认 HEAD 为 `2f453d1` 且 M4-3 改动仍在工作树。
3. 复跑 §7 门禁。
4. 从 §6 第一刀开始 M4-5；M4-4 保持 deferred。
5. 未得到明确指令前，不扩大基础设施范围、不自动 commit/push、不修改 `qaq-agent/` 或其他 session 文档。
