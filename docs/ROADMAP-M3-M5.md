# QAQ Arch 后续阶段路线（M3–M5）

> generated_at: 2026-12-05
> status: `in_progress`
> 当前基线：M1 垂直切片与 M2 召回/文档 parity 已验证。
> 原则：先闭环与可运维，再按真实触顶证据演进；不提前引入分布式基础设施。

## 阶段总览

| 阶段 | 目标 | 核心交付 | 硬退出条件 |
|---|---|---|---|
| M3 | 上传与治理闭环 | 两段式上传、完整写 job、resolve 指纹、策略契约统一、租户迁移、治理 Profile 接缝 | 写路径幂等/状态机/权限/事件链/snapshot/回滚全部通过；默认工程 Profile parity 通过 |
| M4 | 生产运维与发布加固 | OTel/OTLP、指标告警、qaqctl/admin、备份恢复、故障演练、容量报告 | 生产门、真实证书互联、恢复与回滚演练通过 |
| M5 | 规模演进与 SaaS 缝隙 | 按触顶证据引入 Postgres/对象存储/消息队列/ANN/分片/多副本 | 每项基础设施有明确触发指标、迁移方案与回滚路径 |

---

## M3：上传与治理闭环

### M3-1 两段式上传

- `create upload → upload files → commit → validating → ingesting → indexing → succeeded/failed/partial/cancelled`。
- 文件清单、checksum、大小/类型限制、重复上传与断点续传。
- `upload_commit` job 与 ingest job 统一幂等、expected version/seq、read-your-writes。
- 上传失败、取消、partial、dead letter 诊断与恢复。
- M3-1 核心切片已实现 create/upload/commit/get、幂等整文件重传、partial 发布与 admin retry 续跑；Range 断点续传、structured 格式、物理清理仍待收口。
- 验收：重复提交不重复写；同键不同请求 409；504 可找回 job；索引 active 后才 succeeded。

### M3-2 完整写 job 与反馈治理

- 已实现 `feedback/regression/rollback/entry_upsert/entry_edit` 核心业务语义与 read-your-writes。
- 已实现 transient 退避、dead letter、可配置 lease、同 tenant 写顺序与 admin retry 审计。
- 待收口：qaqctl feedback replay/gate/rollback、增量投影性能优化。
- 验收：状态机、幂等、版本冲突、权限负例、故障恢复全部通过。

### M3-3 Resolve 与策略契约统一（已完成）

- 移植旧 anchor 四级重定位与 quote 指纹，覆盖 resolved/drifted/unresolved；suffix 只用于 retrieve anchor_state。
- 统一 PolicySnapshot JSON Schema、Protobuf 与 Go 结构，增加 proto↔schema↔Go 交叉审计。
- 旧 config 到 TOML profile 的兼容适配与 golden fixture。
- Knowledge Profile 不在本工作包实现；统一见 M3-6 与 `docs/ADR-KNOWLEDGE-PROFILE.md`，不得合并进 PolicySnapshot。
- 验收：resolve 对拍旧实现；严格 schema 客户端可校验所有响应。
- 证据：`docs/M3-3-IMPLEMENTATION-REPORT.md`；最终全门禁通过，独立复核 P0/P1=0。

### M3-4 Tenant 迁移与回滚（已完成）

- expand/backfill/dual-read/switch/contract 脚本与演练。
- 旧库物理隔离 + write freeze；新库只读导入，禁止同库 expand。
- internal 保持 v1 ID；非 internal 使用 tenant-aware v2，避免跨租户主键碰撞。
- internal 历史 ID/content_hash/SourceRef/seq/hash 保持不变。
- 按 tenant/project/scope feature flag 灰度、回滚与 clear；contract 只生成准入计划，单独审批后执行。
- 验收：每阶段前后兼容测试、事件链校验、旧路径可读、回滚演练通过。
- 证据：`docs/M3-4-IMPLEMENTATION-REPORT.md`；最终全门禁与 migration drill 通过，独立复核 P0/P1=0。

### M3-5 治理元数据与审计收口（已完成）

- canonical/alias/conflict/anchor/status/version/date/source_type 全链路一致性。
- 写操作、配置变更、admin 操作、迁移操作全部进入审计链。
- 上传与治理专项 contract/security/fault/rollback 报告。
- 验收：M3-5 范围 P0/P1 finding 为 0；M3-6 单独复验。
- 证据：`docs/GOVERNANCE-METADATA-MATRIX.md`、`docs/M3-5-IMPLEMENTATION-REPORT.md`、`var/migration-drill-report.json`。

### M3-6 治理 Profile 接缝（Phase 0/A，已完成）

- 位置理由：依赖 M3-3 策略契约与 M3-5 审计链，同时不阻塞 M3-4 tenant 迁移。
- **M3-6.1 Phase 0**：移植 `credit-v1`、signals、liveness 纯函数，建立旧实现对拍 golden；不改变在线召回或 `/v1/retrieve`。
- **M3-6.2 Phase A1**：扩展 TOML array-of-tables，实现 `kprofile` Snapshot、编译/校验、FileProvider 与原子 reload；`engineering_v1` 为 identity，`product_ops_v1` 仅保留配置示例。
- **M3-6.3 Phase A2**：落地 Protobuf/JSON Schema/Go 契约与交叉审计，RequestContext 增加 Profile 字段，qaqd 做输出投影，cache/trace/audit 绑定双 Snapshot。
- 边界：Profile 不复制 canonical 存储，不改变五路召回/RRF，不物化 Profile 专属索引，不启用产运 Timeline 行为。
- 验收：默认 `/v1/retrieve` 与 credit golden 逐字等价；非法配置失败关闭；reload 失败保留旧版本；缓存隔离与回滚测试通过。
- 证据：`docs/M3-6-IMPLEMENTATION-REPORT.md`、`tests/parity/golden/governance-golden.json`、`tests/parity/golden/retrieve-golden.json`。

---

## M4：生产运维与发布加固

### M4-1 可观测性

- OTLP trace 导出，JSONL 与 OTel 双写。
- `/healthz`、`/readyz`、`/metrics`、pprof admin 端口。
- QPS、p50/p95/p99、阶段耗时、CPU/RSS、backlog、WAL、cache hit、token/存储成本。
- trace 同时关联 policy 与 knowledge profile 的 ID/version/config hash；metrics labels 保持低基数，不直接放 version/hash。
- 低基数 labels、告警规则、trace 与 job/fact/snapshot/profile 关联。

### M4-2 运维入口

- 完善 `qaqctl doctor/config validate/reload/job retry/snapshot status/rollback/verify-chain`。
- 增加 `knowledge-profile validate/list/reload/status`，复用 Provider、权限与审计，不提供直接改库路径。
- admin HTTP API 与 CLI 复用应用服务、权限与审计。
- 真实本地证书三进程 mTLS 互联 smoke；生产强制 mTLS + service identity。
- 状态：M4-2a/M4-2b 已验证；config/snapshot admin、异步 rollback、CLI 与证书边界见 `docs/M4-2b-IMPLEMENTATION-REPORT.md`、`docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。

### M4-3 备份恢复与故障演练

- SQLite/WAL 在线/离线备份与恢复。
- artifact/manifest 备份、checksum 校验、active snapshot 恢复。
- worker/index/SQLite/embedding 故障注入。
- lease 回收、进程重启、事件链与 snapshot 回滚演练。
- 验收：RPO/RTO 有实测记录，恢复后事件链与 active snapshot 一致。
- 状态：M4-3 已验证；active pointer、在线/离线备份、安全恢复与故障演练见 `docs/M4-3-IMPLEMENTATION-REPORT.md`、`docs/BACKUP-RESTORE.md`。

### M4-4 容量与性能记录

- 2 vCPU/4GB 真实基线。
- 13.8k/50k 优先，再决定是否扩到 100k/200k。
- 热查询、唯一查询、项目限定、全局查询、不同 k、ingest 并发、发布期间查询。
- 增加 Profile 投影开销、缓存隔离与默认工程 Profile/显式 Profile 对照。
- 性能只记录与告警；SLO 是否硬化单独决策。
- 状态：`deferred`（2026-12-06 用户决定）；先进入真实业务场景/复赛后再做，不以合成数据补写容量结论。

### M4-5 发布与供应链

- CI 全门禁、action/工具版本 pin、依赖审批、`govulncheck`。
- 演示/生产两道门；生产额外安全、故障、备份、回滚、容量报告。
- 验收：critical/high 漏洞为 0，生产门全部通过，回滚可重复。
- 状态：`internal_demo_gate_verified`；统一演示门、CI pin、供应链证据、交付包构建/校验/包内 smoke 已通过，见 `docs/M4-5-IMPLEMENTATION-REPORT.md`。生产门仍 `blocked`，等待 M4-4 真实容量数据与生产证书生命周期。

---

## M5：规模演进与 SaaS 缝隙

M5 不是首版前置条件；只有 M4 指标触顶或业务明确需要时启动。

### M5-1 存储与消息演进

- SQLite 写入/checkpoint 触顶 → Postgres。
- 跨进程/跨机器 job 投递 → 消息队列；outbox 迁移与双写窗口。
- snapshot artifact 规模/共享需求 → 对象存储。
- 每项变更必须有 shadow 对拍、迁移、回滚和容量证据。

### M5-2 检索演进

- qaq-index p95/内存触顶 → 压缩索引、ANN、分片或独立扩容。
- 多副本一致性、缓存共享、版本化快照分发。
- 保持 `IndexBackend` 与 Search 契约不变，后端替换不污染 qaqd。

### M5-3 多租户与身份

- OIDC/SSO、token 生命周期、服务身份轮换。
- 文档 ACL、字段脱敏、ABAC、租户管理后台。
- 跨租户审计、配额、计费与成本归集。

### M5-4 高可用与成本

- 多可用区、灾备、跨地域副本、RPO/RTO。
- 冷热分层、存储生命周期、成本模型。
- 以真实业务 SLA 驱动，不以最小闭环冒充生产基线。

### M5 退出标准

- [ ] 每项新基础设施都有触顶证据与替代方案评估；
- [ ] 迁移期间行为等价、权限与事件链不回归；
- [ ] 回滚路径实测通过；
- [ ] 容量、成本、SLO 有真实数据；
- [ ] 未引入的基础设施保持 deferred，不提前增加运维面。

---

## 可选业务扩展轨道（不阻塞 M4/M5）

启动条件：M4 生产基线完成，且出现真实产运数据、明确业务负责人与验收集；否则保持 deferred。该轨道不是 M3/M4 硬门，也不占用 M5 的规模演进编号。

### B1 产运 Profile（Phase B）

- Business Timeline 事件查询与距离档位，Timeline 只降权、不直接判 STALE。
- 启用 `product_ops_v1` 的信号绑定、字段投影与 Git/CI 字段隐藏。
- 星火/潮汐/灯塔 mini-suite + 对抗题，验证状态、冲突、过期隔离与 SourceRef。
- 退出条件：Profile 版本可审计，默认工程 Profile 仍保持 parity。

### B2 知识抽取与多模态（Phase C）

- 新增独立 `knowledge_extract` job，不复用 ingest/entry_upsert。
- SourceAdapter/Normalizer、KnowledgeCard/TimelineEvent、upload artifact + `asset_refs`。
- PDF/Office/图片/音频/视频样例；原始资产不进入检索索引。
- 退出条件：抽取事实可回指 SourceRef，资产引用可审计，质量与成本有真实数据。
