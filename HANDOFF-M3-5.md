# HANDOFF · QAQ 新架构 M3-6 压缩恢复索引

> 已被 `HANDOFF-M4.md` 取代；M3-5/M3-6 已完成，当前进入 M4。

> generated_at：2026-12-06
> status：**M3-5 verified / M3-6 ready**
> 用途：上下文压缩后的第一入口；先读本文件，再按 §2 展开详细文档。
> 施工目录：`qaq-arch/`
> 当前提交：`2f453d1`（M3-4 文档收口）
> 实现提交：`feb26d6`（M3-1～M3-4）
> 初始基线：`29b53bc`
> 工作树：包含完整 M3-5 未提交改动；未 push。

## 0. 30 秒恢复

- M1 三进程垂直切片、M2 召回/文档 parity 已完成。
- M3-1 上传、M3-2 写 job/治理、M3-3 resolve/PolicySnapshot、M3-4 tenant 迁移均已收口。
- **M3-5 治理元数据与审计收口已完成**：治理矩阵、写契约、写路径修复、`qaq-ops` 审计链、qaqd trace、生产快照审计全部落地。
- 最终 `generate-check/check/test/parity/smoke/migration-drill/race/audit` 全绿；`govulncheck` 代码受影响漏洞为 0。
- 独立审查：M3-5 最终 P0=0、P1=0。
- 当前目标是 **M3-6 Knowledge Profile Phase 0/A**；尚未开始。
- 不是 M4/M5；不要宣称 M3 完成或生产就绪。

## 1. 当前状态

- Git：`master`，HEAD `2f453d1`；M3-5 改动未提交、未 push。
- M3-5 报告：`docs/M3-5-IMPLEMENTATION-REPORT.md`。
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`。
- 详细恢复入口：`HANDOFF.md`。
- 下一阶段边界：M3-6 Phase 0/A 完成后才进入 M4。

## 2. 读取顺序

1. 本文件。
2. `HANDOFF.md`（详细状态、实现地图、M3-6 工作包）。
3. `docs/M3-5-IMPLEMENTATION-REPORT.md`（上一阶段证据、审查修复与剩余边界）。
4. `docs/GOVERNANCE-METADATA-MATRIX.md`（治理字段单一事实源）。
5. `docs/ROADMAP-M3-M5.md` §M3-6（权威范围与验收）。
6. `docs/IMPLEMENTATION-PLAN.md` §M3-6 与未决项表。
7. `docs/CONTRACT-BASELINE.md`、`docs/GO-INTERFACES.md`、`docs/AUDIT.md`。
8. 设计基线：
   - `docs/ADR-TENANT-MIGRATION.md`
   - `docs/ADR-KNOWLEDGE-PROFILE.md`
   - `docs/M3-3-IMPLEMENTATION-REPORT.md`

## 3. 已定架构与决策（不要重开）

- 首版单机内部服务，单组织多项目；预留 SaaS 演进缝隙。
- 三进程：`qaqd` API/Query、`qaq-worker` 唯一写者、`qaq-index` 检索；SQLite/WAL 事实源。
- 对外 HTTP/JSON + OpenAPI，对内 gRPC/Protobuf；tenant/project/org 隔离。
- PolicySnapshot 扁平 canonical；`min_sim` 单源在顶层，SearchRequest optional 传递；`policy_id` 保留所选 profile 身份。
- resolve 使用 index 四级重定位；`drifted/unresolved` 均 HTTP 200；普通 fetch 多匹配仍 409。
- internal 保持 v1 ID；非 internal 使用 tenant-aware v2 ID。
- 旧库物理隔离 + write freeze；backfill 只读源库且只允许 internal；legacy 表保留。
- `[migration]` 独立于 PolicySnapshot；`new` 关闭 legacy sync；Unix SIGHUP reload，Windows 重启生效。
- contract 只提供准入计划，尚未删除旧路由/旧列。
- KnowledgeProfileSnapshot 独立于 PolicySnapshot；不得合并。
- 运维审计使用 `qaq-ops` tenant 事件链；internal 历史链不可修改。
- alias/conflict 采用最小闭环：既有 entry 不可原地修改或清空；historical 内容不可复活。

## 4. M3-5 已完成内容

### 4.1 治理元数据

- `canonical_id/alias/folded_into/conflict/conflict_with/anchor_state/status/version/date/source_type` 全链路矩阵冻结。
- `m3_governance_metadata_parity` 锁定 RawCandidate、Representative、worker Entry 写契约与 qaqd view/schema。
- ingest/entry 治理变更不再被幂等吞掉；source_type 事件与事实一致；version 前置与文档级版本分配统一。
- `supersedes_id` 贯通 index、artifact、fetch、resolve 与 legacy entries。

### 4.2 审计链

- 生产快照发布、rebuild、rollback 统一写 `snapshot.activation_requested/completed/failed`。
- qaqctl snapshot rollback 走 worker；index 直接激活仅允许 worker service identity。
- config/admin/migration 操作写 `qaq-ops` 链；migration drill 验证 internal 链逐行不变。
- qaqd 12 类端点与 migration reload 写 JSONL/OTel trace；敏感原文禁入。

### 4.3 证据

- `docs/M3-5-IMPLEMENTATION-REPORT.md`
- `var/migration-drill-report.json`
- `scripts/smoke.sh`：治理、trace、快照审计断言通过。
- 独立复核：P0=0、P1=0。

## 5. M3-6 工作包

### M3-6.1 Phase 0：治理基线移植

- 移植 `credit-v1`、signals、liveness 纯函数。
- 建立旧实现对拍 golden，默认权重与档位不变。
- 不改变在线召回或 `/v1/retrieve`。

### M3-6.2 Phase A1：Profile 契约与文件 Loader

- 扩展 TOML array-of-tables。
- 实现 `kprofile` Snapshot、编译/校验、FileProvider、原子 reload。
- `engineering_v1` 为 identity；`product_ops_v1` 仅配置示例。

### M3-6.3 Phase A2：上下文、审计与默认 parity

- Protobuf/JSON Schema/Go 契约与交叉审计。
- RequestContext 增加 Profile 字段；qaqd 输出投影。
- cache/trace/audit 绑定双 Snapshot。
- 默认 `/v1/retrieve` 与 credit golden 逐字等价。

## 6. 已验证门禁

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/smoke.sh
bash scripts/migration-drill.sh
bash scripts/check.sh race
bash scripts/check.sh audit
```

- `govulncheck`：代码受影响漏洞为 0。
- migration drill：源库校验和不变、internal 链逐行不变、`qaq-ops` 链 seq/hash 连续。
- smoke：治理字段、trace、生产快照 requested/completed 审计通过。

## 7. 已知边界

- M3-5 改动未提交；未得到明确指令前不 commit/push。
- config 审计写当前 `storage.path`，迁移阶段审计写目标库，可能是不同 SQLite 文件。
- 配置文件与 applied 审计非原子；applied 失败时配置可能已修改并记录 failed。
- 进程在 started/requested 后崩溃可能留下未闭合审计；恢复扫描器留待 M4。
- qaq-index 重启后 qaqctl rollback 的内存预取可能失败；worker/manifest 恢复路径可用。
- 生产激活重试会成对追加终态事件，属于可读性噪声。
- M3-1 不支持 Range/分片断点续传；上传格式仅 `md/text`；artifact 物理清理未实现。
- qaqctl feedback replay/gate/rollback 尚未实现。
- OTLP exporter、真实证书互联、备份恢复、容量压测未做。
- contract 尚未执行；旧同步适配仍保留一个发布周期。

## 8. 审计指针

- 初始基线：`29b53bc feat: land M1 vertical slice and M2 recall parity`
- M3-4 实现：`feb26d6 feat: land M3-4 tenant migration and rollout controls`
- 文档收口：`2f453d1 docs: checkpoint M3-4 completion and M3-5 handoff`
- M3-5 报告：`docs/M3-5-IMPLEMENTATION-REPORT.md`
- 治理矩阵：`docs/GOVERNANCE-METADATA-MATRIX.md`
- Tenant ADR：`docs/ADR-TENANT-MIGRATION.md`
- Knowledge Profile ADR：`docs/ADR-KNOWLEDGE-PROFILE.md`
- 路线：`docs/ROADMAP-M3-M5.md`
- 总计划：`docs/IMPLEMENTATION-PLAN.md`
- 迁移演练：`scripts/migration-drill.sh`、`var/migration-drill-report.json`

## 9. 压缩后动作

1. 先读本文件与 `HANDOFF.md`。
2. 运行 `git status --short --branch` 和 `git log -3 --oneline`，确认 HEAD 为 `2f453d1` 且 M3-5 改动仍在工作树。
3. 复跑 §6 门禁。
4. 从 M3-6 Phase 0 开始，先移植纯函数与 golden，不直接接入在线召回。
5. 未得到明确指令前，不扩大基础设施范围、不自动 commit/push、不修改 `qaq-agent/` 或其他 session 文档。
