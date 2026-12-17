# HANDOFF · QAQ 新架构 M4-5 阶段索引

> generated_at：2026-12-06
> status：**M3 verified / M4-1 verified / M4-2a verified / M4-2b verified / M4-3 verified / M4-4 deferred / M4-5 internal_demo_gate_verified / production_gate_blocked**
> 用途：M4-5 详细恢复上下文；最新压缩恢复入口为 `HANDOFF-M4-5-CLOSEOUT.md`。
> 施工目录：`qaq-arch/`
> 当前提交：`2f453d1`（M3-4 文档收口）
> 实现提交：`feb26d6`（M3-1～M3-4）
> 初始基线：`29b53bc`
> 工作树：包含完整 M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 未提交改动；未 push。

## 0. 30 秒恢复

- M1 三进程垂直切片、M2 召回/文档 parity 已完成。
- M3-1～M3-6 已收口；M3-5/M3-6 最终 P0=0、P1=0。
- **M4-1 可观测性已完成**：OTLP/HTTP + JSONL 双写、W3C trace、三进程 admin/metrics/pprof、低基数指标与采样。
- **M4-2a 运维入口已完成**：Knowledge Profile/job admin、qaq-ops 审计、doctor 与真实 mTLS smoke。
- **M4-2b config/snapshot 运维已完成**：config GET/validate/reload、异步 snapshot rollback、CLI、脱敏与证书边界文档。
- **M4-3 备份恢复已完成**：schema v8 active pointer、index 启动恢复、在线/离线备份、verify/restore、故障演练与 RPO/RTO。
- **M4-5 内部演示门已完成**：统一门禁、CI SHA pin、供应链证据、交付包构建/校验与包内 smoke 全部通过。
- M4-5 最终 23 个门禁命令退出码为 0（含 Plugin 门禁）；Python 单测 53 passed / 3 skipped；独立审查 P0=0、P1=0。
- **M4-4 容量与性能记录仍 `deferred`**：等待真实业务场景/复赛数据，不以合成数据补写容量结论。
- 当前下一动作是**交付侧构建演示/验收物**；干净提交后再跑 CI 发布候选。
- 不是生产就绪；生产证书生命周期、真实容量数据、生产门尚未完成。

## 1. 当前状态

- Git：`master`，HEAD `2f453d1`；M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动未提交、未 push。
- 最近报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`。
- 详细恢复入口：`HANDOFF.md`。
- M4 总索引：`HANDOFF-M4.md`。
- 交付侧入口：`HANDOFF-DELIVERY.md`。
- 跨 Session 交付 handoff：`ho_d69e3e37dd5f`（发往 `user-global`，等待交付侧接手）。
- 当前阶段边界：M4-5 内部演示门已验证；生产门 blocked；M4-4 deferred。

## 2. 读取顺序

1. 本文件。
2. `HANDOFF.md`（详细状态、实现地图、M4 工作包）。
3. `docs/M4-5-IMPLEMENTATION-REPORT.md`（最近证据、纠偏与剩余边界）。
4. `delivery/RELEASE-GATE.md`（演示门/生产门检查表）。
5. `docs/DEPENDENCY-POLICY.md`（依赖审批与供应链基线）。
6. `docs/M4-3-IMPLEMENTATION-REPORT.md`（备份恢复证据）。
7. `docs/BACKUP-RESTORE.md`（备份恢复 operator runbook）。
8. `docs/M4-2b-IMPLEMENTATION-REPORT.md`（config/snapshot 证据）。
9. `docs/M4-2a-IMPLEMENTATION-REPORT.md`（运维入口证据）。
10. `docs/M4-1-IMPLEMENTATION-REPORT.md`（可观测性证据）。
11. `docs/ROADMAP-M3-M5.md` §M4（权威范围与验收）。
12. `docs/IMPLEMENTATION-PLAN.md` §M4。
13. `docs/CONTRACT-BASELINE.md`、`docs/GO-INTERFACES.md`、`docs/AUDIT.md`。
14. `docs/ADR-TENANT-MIGRATION.md`、`docs/ADR-KNOWLEDGE-PROFILE.md`、`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。
15. `HANDOFF-DELIVERY.md`（交付侧构建入口）。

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

## 4. 已完成阶段摘要

### 4.1 M4-1 可观测性

- OTLP/HTTP + JSONL 双写、W3C trace、三进程 admin/metrics/pprof、低基数指标与采样。

### 4.2 M4-2a 运维入口

- Knowledge Profile/job admin、qaq-ops 审计、doctor、真实临时证书三进程 mTLS smoke。

### 4.3 M4-2b Config/Snapshot

- config GET/validate/reload、CLI config reload、脱敏检查视图、expected-hash 并发控制。
- 异步 `snapshot_rollback` job、snapshot status、AllAccess 跨租户 job 轮询。
- 生产证书管理边界文档；未实现签发、轮换、吊销与秘密管理。

### 4.4 M4-3 备份恢复

- schema v8 active pointer、worker 发布前落库、qaq-index 启动恢复。
- 在线/离线备份、manifest/checksum/integrity/artifact 引用校验、安全 restore。
- 故障演练与 RPO/RTO：RPO=0 events、RTO=946ms。

## 5. M4-5 已完成与下一动作

### 5.1 已完成

- 统一演示门 `scripts/release_gate.py`：23 个命令（含 Plugin 门禁）全部通过。
- CI action 固定完整 SHA；`--require-clean` 覆盖 dirty、assume-unchanged 与 skip-worktree。
- 供应链证据：模块清单、工具版本/lock、audit 日志、发布门报告。
- 交付包：四二进制构建、manifest 自洽校验、包内 smoke；事后 `--verify` 仍通过。
- 依赖审批基线：`docs/DEPENDENCY-POLICY.md`。
- 独立审查最终复验：P0=0、P1=0。

### 5.2 生产门仍阻塞

- M4-4 真实容量/成本数据仍 `deferred`。
- 生产证书签发、轮换、吊销与秘密管理未实现。
- 当前工作树未提交；干净提交上的 CI 发布候选尚未运行。
- manifest 仅自洽校验，未提供密码学签名/带外可信摘要。

### 5.3 下一动作

1. 交付侧复用 `delivery/` 资产，补演示语料、验收报告与安装/升级/回滚手册。
2. 用户明确后再 commit/push，并在干净提交上跑 CI 发布候选。
3. 真实业务数据到位后补 M4-4，再评估生产门与 M5。

## 6. 交付侧协作

- 交付侧入口：`HANDOFF-DELIVERY.md`。
- 已发送 handoff：`ho_d69e3e37dd5f`，目标 `user-global`，状态 pending。
- 交付侧优先构建：演示语料包、验收报告、安装/升级/回滚手册与最终交付文档；复用已有 `delivery/` 可运行包。
- 契约或行为变更必须先回架构 session 评审。

## 7. 已验证门禁

```text
python scripts/release_gate.py --version dev
python -m unittest scripts/test_release_gate.py delivery/scripts/test_package.py
python scripts/audit_static.py
python delivery/scripts/package.py --verify dist/qaq-delivery-dev-20261206T091007Z
```

统一门禁内部已执行 generate-check/check/test/parity/smoke/smoke-mtls/plugin-test/plugin-smoke/migration-drill/backup-restore-drill/race/audit/package-test/package-build/package-verify/package-smoke。

- 23 个命令（含 Plugin 门禁）退出码全部为 0；Python 单测 53 passed / 3 skipped。
- `govulncheck`：代码受影响漏洞为 0。
- 默认 `/v1/retrieve` golden 不变。
- 最终交付包 manifest SHA-256：`3d0a66781749367ce417a2cf0906aadf1e6131fa99b5a5436b99b609addefe4e`。
- 独立审查：M4-5 最终 P0=0、P1=0。

## 8. 已知边界

- M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动未提交；未得到明确指令前不 commit/push。
- M4-4 deferred；没有真实容量曲线，不能宣称性能 SLO 或生产容量。
- M4-5 生产门 blocked；干净提交上的 CI 发布候选尚未运行。
- manifest 仅自洽校验，未提供密码学签名或带外可信摘要。
- 备份为全量复制，暂无增量、保留策略或对象存储。
- restore 为单文件级原子性，不是跨 DB/artifacts 的多文件事务。
- offline backup 与 restore `--confirm-stopped` 是 operator 契约，工具无法可靠判断所有进程已停。
- qaq-index 的 WAL 只读连接仍需要数据库目录的 `-shm` 写权限。
- 单个 tenant 的 orphan/divergent active pointer 会使 qaq-index 整体失败关闭。
- 旧版本 DB 若保存绝对 artifact URI，运行时仍需恢复到原路径；M4-3 起新写入使用相对 URI。
- Windows junction/reparse point 在 snapshot root 中仍可能得到不直观诊断，当前失败关闭。
- snapshot history 无分页；`in_progress` 恒为 `null`。
- 生产证书生命周期、真实容量数据、生产门未完成，不能宣称生产就绪。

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
- M4-5 报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`
- 发布门：`delivery/RELEASE-GATE.md`
- 依赖基线：`docs/DEPENDENCY-POLICY.md`
- 发布门报告：`var/release-gate-report.json`
- 供应链证据：`var/release-evidence/`
- 备份 runbook：`docs/BACKUP-RESTORE.md`
- 证书边界：`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`
- 交付入口：`HANDOFF-DELIVERY.md`
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`
- Tenant ADR：`docs/ADR-TENANT-MIGRATION.md`
- Knowledge Profile ADR：`docs/ADR-KNOWLEDGE-PROFILE.md`
- 路线：`docs/ROADMAP-M3-M5.md`
- 总计划：`docs/IMPLEMENTATION-PLAN.md`
- mTLS smoke：`scripts/smoke-mtls.sh`
- 备份演练：`scripts/backup-restore-drill.sh`

## 10. 压缩后动作

1. 先读 `HANDOFF-M4-5-CLOSEOUT.md`，再按需读本文件、`docs/M4-5-IMPLEMENTATION-REPORT.md` 与 `HANDOFF.md`。
2. 运行 `git status --short --branch` 和 `git log -3 --oneline`，确认 HEAD 为 `2f453d1` 且 M4-5 改动仍在工作树。
3. 需要复验时运行 §7 门禁；当前本地演示门已通过。
4. 推进交付侧演示/验收物；M4-4 保持 deferred，生产门保持 blocked。
5. 未得到明确指令前，不扩大基础设施范围、不自动 commit/push、不修改 `qaq-agent/` 或其他 session 文档。
