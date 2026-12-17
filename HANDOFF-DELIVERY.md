# HANDOFF · QAQ 交付侧入口

> generated_at：2026-12-06
> status：**架构实现大部分完工 / M4-5 内部演示门已验证 / Plugin 0.2.0 源码与真实栈验证完成 / 新旧 Plugin Bundle 已打包 / 交付物构建 next**
> 面向：交付、部署、演示与验收 session
> 施工目录：`qaq-arch/`
> 当前提交：`2f453d1`（M3-4 文档收口）
> 工作树：M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5/Plugin 0.2.0 改动未提交、未 push。
> 跨 Session handoff：`ho_c7ca29562789`（发往 `user-global`，等待交付侧接手；取代 `ho_d69e3e37dd5f`）。

## 0. 30 秒恢复

QAQ 是面向知识密集型、多项目并行团队的文档治理聚合问答 Agent。当前首版定位为**单机内部服务**，保留未来 SaaS 多租户演进缝隙。

三进程职责：

- `qaqd`：HTTP API、鉴权、Policy/Knowledge Profile 解析、query embedding、EvidenceBundle 装配、旧同步适配。
- `qaq-worker`：唯一事实写者，负责 jobs/outbox、ingest、feedback、索引构建、快照发布与运维审计。
- `qaq-index`：五路召回、RRF、资格门、折叠、fetch/resolve、不可变快照加载与 active pointer 恢复。
- `qaqctl`：doctor、config/profile/snapshot/job/backup 等运维入口。

存储与契约：

- SQLite/WAL 为事实源；worker 单写，qaqd/qaq-index 只读。
- 对外 HTTP/JSON + OpenAPI；对内 gRPC/Protobuf。
- tenant/project/org/scope 隔离；SourceRef + CitationEnvelope。
- PolicySnapshot 与 KnowledgeProfileSnapshot 独立；默认 `engineering_v1`。
- 新写路径以异步 job 为主；旧 `/v1` 同步接口保留一个发布周期。

## 1. 当前已验证状态

- M1：三进程垂直切片完成。
- M2：召回与文档 parity 完成，默认 `/v1/retrieve` golden 不变。
- M3-1～M3-6：上传、job 运行时、治理、resolve/PolicySnapshot、tenant 迁移、Knowledge Profile 全部收口。
- M4-1：OTLP/JSONL 双写、W3C trace、metrics/admin/pprof、采样与告警样例完成。
- M4-2a：Knowledge Profile/job admin、qaq-ops 审计、doctor、真实 mTLS smoke 完成。
- M4-2b：config GET/validate/reload、异步 snapshot rollback、snapshot status、CLI 与证书边界完成。
- M4-3：schema v8 active pointer、index 启动恢复、在线/离线备份、verify/restore、故障演练完成。
- M4-5：统一演示门、CI action pin、供应链证据、交付包构建/校验与包内 smoke 已完成。
- Plugin 0.2.0：双模式 MCP 源码已完成；Node 20/20、真实三进程 `v1`/`auto`/`legacy` 均通过；omkc 全局安装为 `qaq-query-arch`，工具名 `query_arch`，与旧版 `query` 并存；同一后端真实调用对照均 HTTP 200。
- 备份演练实测：RPO=0 events、RTO=946ms。
- 独立审查：上述阶段最终 P0=0、P1=0。

M4-4 容量与性能记录已 `deferred`，等待真实业务场景/复赛数据；M4-5 本地内部演示门已验证，生产门仍 `blocked`。**现在不能宣称生产就绪。**

## 2. 交付侧必读

1. `HANDOFF-M4-5-CLOSEOUT.md`：最新压缩恢复索引。
2. `HANDOFF.md`：详细状态、实现地图与 M4 工作包。
3. `README.md`：能力、快速开始、端口与验证状态。
4. `docs/M4-5-IMPLEMENTATION-REPORT.md`：发布门、供应链与交付包证据。
5. `docs/PLUGIN-0.2.0-IMPLEMENTATION-REPORT.md`：双模式 Plugin 与真实栈验证证据。
6. `omkc-plugins/qaq-query/README.md`：Plugin 源码、安装与兼容性说明。
7. `delivery/RELEASE-GATE.md`：演示门/生产门检查表。
8. `docs/ARCHITECTURE.md`：三进程架构、信任边界、故障域与不变量。
9. `docs/CONTRACT-BASELINE.md`：冻结契约与行为边界。
10. `docs/BACKUP-RESTORE.md`：备份、校验、恢复与 RPO/RTO runbook。
11. `docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`：生产证书管理边界。

## 3. 可直接使用的交付资产

### 3.1 构建产物

```text
cmd/qaqd
cmd/qaq-worker
cmd/qaq-index
cmd/qaqctl
```

构建与验证入口：

```text
make generate-check
make check
make test
make parity
make smoke
make smoke-mtls
make plugin-test
make plugin-smoke
make migration-drill
make backup-restore-drill
make race
make audit
```

### 3.2 契约与配置

- `api/openapi/openapi.json`：对外 HTTP/JSON 契约。
- `api/proto/`、`api/gen/go/`：内部 gRPC 契约与生成物。
- `api/schemas/`：JSON Schema，包括 backup manifest。
- `deploy/config.example.toml`：单机配置样例。
- `deploy/knowledge-profiles/`：Knowledge Profile 示例。
- `deploy/prometheus-alerts.yml`：告警样例。

### 3.3 运维与验收

- `scripts/smoke.sh`：三进程 ingest/search/fetch/resolve/job/upload/反馈/entry/审计 smoke。
- `scripts/smoke-mtls.sh`：真实临时证书三进程与 admin/CLI/负例 smoke。
- `scripts/migration-drill.sh`：tenant 迁移与回滚演练。
- `scripts/backup-restore-drill.sh`：备份、恢复、损坏、覆盖保护与 fail-closed 演练。
- `var/backup-restore-drill-report.json`：最近一次 RPO/RTO 报告。
- `var/plugin-smoke-report.json`：Plugin `v1`/`auto`/`legacy` 真实栈报告。

### 3.4 Plugin 源码

- `omkc-plugins/qaq-query/server.mjs`：0.2.0 双模式 MCP stdio Plugin。
- `omkc-plugins/qaq-query/kimi.plugin.json`：启动清单。
- `omkc-plugins/qaq-query/README.md`、`COMPATIBILITY.md`：安装、契约与边界。
- `scripts/plugin-smoke.py`：真实三进程验证。
- Plugin 源码不在四二进制 `delivery/` 包内；交付侧按源码交付/打包。
- 新旧 Plugin bundle：`../delivery/qaq-plugin-bundle-20261206T094041Z.zip`，32,279 bytes，SHA-256 `7b6c3a526191fcc56842d224de65bd6044f8d7b7cc332d60055b406babeab73e`。
- bundle 明确标注：`qaq-agent-main-loop/qaq-query` → `query`；`qaq-arch-experiment-loop/qaq-query-arch` → `query_arch`。

## 4. 交付侧建议施工顺序

1. **源码包**：固定 Go/Node 版本，包含四二进制源码、Plugin 0.2.0 源码与验证脚本。
2. **最小闭环 Compose**：由最小闭环基于源码提供可验证 Compose；架构侧不提供 Dockerfile/Compose。
3. **演示包**：示例 corpus、Profile、一键 smoke、API/CLI/Plugin 示例与预期输出。
4. **验收包**：契约、权限、故障、恢复、事件链、snapshot 与 Plugin 双模式验收。
5. **交付文档**：架构一页纸、安装/升级/回滚手册、备份恢复 runbook、已知限制与生产前检查表。
6. **视频素材**：Plugin 视频暂不启动；待当前架构与最小闭环验证后排期。

## 5. 交付验收最低门

- 四二进制可在干净环境构建并启动。
- `make smoke`、`make smoke-mtls`、`make plugin-test`、`make plugin-smoke`、`make migration-drill`、`make backup-restore-drill` 通过。
- Plugin `v1`/`auto`/`legacy` 真实栈均返回紧凑证据，native 保留 evidence_id/source_ref 与权威 context。
- OpenAPI/JSON Schema/Protobuf 生成物无漂移。
- 默认 `/v1/retrieve` golden 不变。
- admin 401/403、租户隔离、stale hash、immutable config、missing snapshot、损坏备份、覆盖保护均有负例。
- 备份恢复后 Search/Fetch/Resolve、事件链、active snapshot 与 SQLite integrity 一致。
- 交付文档明确未完成项，不把内部验证写成生产 SLA。

## 6. 红线与未完成项

- 不修改 `qaq-agent/` 生产代码、历史结果或其他 session 文档。
- 不自动 commit/push；提交与发布需用户明确授权。
- 不在交付侧引入 Postgres/Kafka/Kubernetes/外部向量库，除非有触顶证据与单独审批。
- 不绕过 worker 单写、qaqd 只读、tenant/project/scope 隔离与事件链。
- 不把 M4-3 备份表述为增量备份或跨文件事务。
- 架构侧不提供 Dockerfile/Compose；可验证 Compose 由最小闭环基于源码准备。
- Plugin 是 MCP stdio 适配器，不是 qaq-arch Plugin Host。
- 生产证书签发、轮换、吊销、秘密管理尚未实现。
- 2 vCPU/4GB 真实容量曲线与性能 SLO 尚未完成；M4-5 生产门仍 `blocked`。
- SSO、文档 ACL/ABAC、snapshot history 分页、增量备份/保留策略尚未实现。
- Windows junction/reparse point 诊断仍为 accepted P2。

## 7. 建议第一刀

交付侧先读取本文件、`README.md` 与 `delivery/RELEASE-GATE.md`，复用已有 `delivery/` 资产：

1. 基于 Plugin 0.2.0 源码与 `plugin-smoke.py` 准备最小闭环可验证 Compose；
2. 补演示语料包与验收报告；
3. 在干净提交上跑 CI 发布候选并归档证据；
4. 明确内部演示交付边界，不把演示门写成生产 SLA。

架构侧等待真实业务数据后再补 M4-4；契约或行为变更必须先回架构 session 评审。
