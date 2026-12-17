# QAQ Arch 审计工作流

> status: `audit_workflow`
> 目标：用可重复命令与人工对抗用例审计契约、权限、故障、事件链、snapshot 与供应链。
> 原则：失败关闭；负结果必须归档；性能只记录与告警，不替代 correctness 审计。

## 1. 审计入口

```bash
# 文档、CI、TOML/profile 与安全默认值静态审计
python scripts/audit_static.py

# 完整审计
make tools
make generate-check
make check
make test
make race
make audit
make smoke
```

`make audit` 执行：

1. `scripts/audit_static.py`：工作流资产、Mermaid 图、CI Go 版本、TOML/profile、`insecure_dev` 守卫；
2. `go mod tidy -diff`：模块文件不得漂移；
3. `go mod verify`：校验依赖模块内容；
4. `go run ./cmd/qaqctl contract audit --root .`：编译 JSON Schema、校验 OpenAPI 引用、4 个 P0、M3 上传契约与 PolicySnapshot 三契约 parity；
5. `.tools/bin/govulncheck ./...`：扫描已知 Go 漏洞。

Windows：

```powershell
python scripts\audit_static.py
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check.ps1 -Mode audit
```

## 2. 审计矩阵

| 维度 | 主要风险 | 自动命令 | 必须覆盖的负例/人工检查 | 证据 | 是否阻断 |
|---|---|---|---|---|---|
| 契约 | Protobuf/OpenAPI/JSON Schema 漂移；PolicySnapshot 三契约不一致；resolve 指纹回归；4 个 P0 未并入 | `make generate-check`；`make check`；`make test`；`make audit` | 同键不同请求 409；默认正文不截断；PolicySnapshot proto↔schema↔Go parity；resolve quote 命中/漂移；旧适配 409/403/400/503/504；504 带 job_id；生产 mTLS | 契约 diff、生成差异、契约测试报告、resolve golden | 是（P0） |
| 格式/静态 | 未格式化、vet 问题、构建失败 | `make check` | 生成物不得手改；`-mod=readonly` 下不得改 go.mod/go.sum | 命令、退出码、gofmt 输出 | 是 |
| 单元/契约测试 | 逻辑回归、flaky 被重试掩盖 | `make test` | `-count=1`；负例必须真实失败，不允许 skip 冒充通过 | 测试日志、失败清单 | 是 |
| 竞态 | job claim、cache、snapshot 指针、只读事务并发问题 | `make race` | worker 单写 + qaqd 并发读；lease 回收；发布/回滚并发 | race 报告 | 是 |
| 权限 | tenant/project/org 越权；global 写；Plugin 提权；fetch/resolve 泄露 | `go test ./... -count=1 -run 'Test(Permission|Auth|Tenant|Project|Org|MTLS|Plugin|Fetch|Resolve)'` | 跨租户 Search/Fetch；裸 SourceRef 多匹配 409；普通 Plugin admin scope 拒绝；生产禁 `insecure_dev` | 权限矩阵、负例响应、审计日志 | 是（P0） |
| 故障 | index/worker/embedding/SQLite 不可用被静默兜底；超时映射错误 | `go test ./... -count=1 -run 'Test(Fault|FailClosed|Timeout|Unavailable|Deadline)'` | index 503 不返回空结果；embedding 失败不调用 index；worker 503 不本地写；504 可找回 job；OTel 失败不影响业务 | 故障注入报告、错误信封样本 | 是（P0） |
| 事件链 | 跨租户 prev_hash、历史链重算、事件与事实不同事务 | `go test ./... -count=1 -run 'Test(EventChain|TenantChain|Outbox|Transaction)'`；`go run ./cmd/qaqctl --config deploy/config.example.toml verify-chain --tenant internal` | internal 历史 ID/content_hash/SourceRef/seq/hash 不重算；跨租户链接判非法；事务回滚不丢事件 | verify-chain 输出、链头/链尾、golden hash | 是（P0） |
| snapshot | checksum/schema/dimension 不校验；半加载覆盖旧 active；回滚失败 | `go test ./... -count=1 -run 'Test(Snapshot|Checksum|Publish|Rollback|ActivePointer)'`；`go run ./cmd/qaqctl --config deploy/config.example.toml snapshot status --tenant internal` | artifact 损坏拒绝加载；发布失败保留旧 active；ingest 未 active 不 succeeded；rollback 不删事实 | manifest、checksum、发布/回滚时间线 | 是（P0） |
| 异步 job | 幂等作用域错误、lease 失效、dead letter 丢诊断、read-your-writes 过早 | `go test ./... -count=1 -run 'Test(Job|Idempotency|Lease|Retry|DeadLetter|ReadYourWrites|Upload)'` | 幂等命中先于版本检查；transient 重试/权限错误不重试；同 tenant 顺序；succeeded 后立即可见 | job 状态机轨迹、outbox/lease 记录 | 是（P0） |
| 供应链 | 未审批依赖、模块篡改、已知漏洞、工具版本漂移 | `make audit` | 审查 `go.mod/go.sum` diff；新依赖先审批；工具 pin 与 lock 一致；critical/high 漏洞清零 | `go mod tidy -diff`、`go mod verify`、govulncheck 报告、工具版本 | 是（P0） |
| 配置 | profile 合并顺序错误、请求覆盖旋钮、旧 config 迁移默认值漂移、生产降级 insecure | `python scripts/audit_static.py`；`go run ./cmd/qaqctl --config deploy/config.example.toml config validate`；`go test ./internal/policy -run Legacy` | default → tenant → project；请求只能选 policy_id；旧 config 未知策略字段失败关闭；显式 0 语义保留；非法配置 reload 保留旧配置 | 校验输出、config_hash、reload 审计、legacy golden | 是（P0） |
| 迁移/灰度 | 旧库被写、internal 历史被重算、跨租户 ID 碰撞、backfill 静默覆盖、switch 后 legacy 仍可写 | `make migration-drill`；`go test ./internal/migration ./internal/tenant ./internal/migrationflag` | 源库校验和不变；事件链 0x1f 全量通过；目标异值失败关闭；checkpoint 可续跑；new 模式 legacy sync 404；rollback 恢复旧模式 | migration drill 报告、逐表 checksum、事件链、配置切换记录 | 是（P0） |
| 治理元数据 | 字段/默认值/枚举漂移；治理变更被幂等吞掉；跨租户关系泄露 | `make audit`；`go test ./internal/ingest ./internal/index ./internal/qaqd -count=1` | canonical/alias/conflict/anchor/status/version/date/source_type 矩阵一致；同内容治理变更 409；关系目标同租户同项目同 scope | `docs/GOVERNANCE-METADATA-MATRIX.md`、`m3_governance_metadata_parity`、治理回归测试 | 是（P0） |
| Knowledge Profile | Profile 契约漂移；默认 retrieve 变化；投影越权；reload 静默切换 | `make audit`；`go test ./internal/governance ./internal/kprofile ./internal/qaqd -count=1` | credit/signals/liveness golden；三个模板加载；默认 retrieve 逐字等价；未知 Profile fail closed；hide/protect；reload 失败保留旧版 | `docs/M3-6-IMPLEMENTATION-REPORT.md`、`m3_knowledge_profile_parity`、governance/retrieve golden | 是（P0） |
| 可观测/审计 | 原始 query/token 泄露到 label；trace 链断裂 | `go test ./... -count=1 -run 'Test(Observability|Trace|Audit)'` | JSONL + OTel 双写；request_id/trace_id 贯穿；metrics label 无敏感原文 | trace 样本、metrics label 清单 | 是 |

> 测试名是 M1–M4 的命名契约。实现阶段必须保留这些可 grep 的前缀，便于审计命令稳定执行。

## 3. 契约审计细则

### 3.1 4 个 P0 correctness

- [x] 幂等键包含 `tenant_id + actor_or_service_identity + job_type + idempotency_key`。
- [x] `FindJobByIdempotencyKey` 能找回原 job；同键不同规范化请求返回 409；幂等命中先于版本前置条件。
- [x] `search_inline_text_max_chars` 默认 `0`；显式截断返回 `text_truncated/text_sha256/fetch_handle` 且可回查完整正文。
- [x] 旧同步适配 terminal error 映射回 409/403/400/503/504，不得统一 500/202；504 带 `job_id`。
- [x] `insecure_dev` 显式、仅 dev、loopback、启动告警；production 强制 mTLS + service identity。

### 3.2 契约一致性

- [x] OpenAPI `schema_version`、`/v1` 路径、错误信封五字段齐全。
- [x] Protobuf context 包含 tenant/actor/request/trace/policy/config/project/org 与 knowledge profile 三元组。
- [x] SearchResponse 包含 raw candidates 与 representatives，顺序稳定，representative 字段齐全。
- [x] CitationEnvelope 与 EvidenceBundle 字段齐全，SourceRef 保持 `path#section~block`。
- [x] PolicySnapshot Go/Protobuf/JSON Schema 字段、类型、必填项与默认值由 `m3_policy_snapshot_parity` 锁定。
- [x] KnowledgeProfileSnapshot Go/Protobuf/JSON Schema 与 RequestContext 三元组由 `m3_knowledge_profile_parity` 锁定。
- [x] 治理元数据字段、枚举、默认值与 qaqd 视图由 `m3_governance_metadata_parity` 锁定，语义见 `docs/GOVERNANCE-METADATA-MATRIX.md`。
- [x] Resolve 四级重定位与 quote 指纹通过旧实现 golden；drifted/unresolved 均 200，普通 fetch 歧义仍 409。
- [x] 核心 job type 终态与 read-your-writes 已实现；legacy entries get/search 与 qaqctl feedback 运维待收口。

### 3.3 M3-5 运行时审计链

| 操作 | 审计通道 | 关键事件 | 硬约束 |
|---|---|---|---|
| ingest / entry / feedback / upload | tenant event chain + outbox | `ingest`、`entry_upsert/edit`、治理事件、upload 事件 | 事件与事实同事务；治理字段进入 payload |
| snapshot 发布 / rebuild / rollback | `qaq-ops` event chain | `snapshot.activation_requested/completed/failed`、`snapshot.rebuild_requested/failed`、`snapshot.rollback_requested` | requested 审计失败不激活；生产发布与 qaqctl rollback 均走 worker |
| migration switch / rollback / clear | `qaq-ops` event chain | `config.migration_change_requested/applied/failed` | actor 必填；requested 审计失败不改配置 |
| migration expand / backfill / verify | `qaq-ops` event chain | `migration.<stage>_started/completed/failed` | internal 事件链逐行不变 |
| qaqd 读与写请求 | JSONL + OTel trace | `search/fetch_evidence/fetch_document/resolve/job_*/upload_*` | 可关联 request/trace/job/fact/snapshot；禁敏感原文 |
| qaqd migration reload | JSONL + OTel trace | `migration_reload` | 成功与失败均记录；失败保留旧配置 |
| qaqd knowledge profile reload（admin HTTP） | `qaq-ops` event chain + JSONL/OTel trace | `knowledge_profile.reload_requested/applied/failed` | requested 审计失败不 reload；记录 tenant/project/profile 与 old/new policy/profile 身份；qaqd 通过 worker 单写审计 |
| qaqd knowledge profile reload（SIGHUP） | JSONL + OTel trace | `knowledge_profile.reload_requested/applied/failed` | host-trust 路径；失败保留旧 Provider；不写 qaq-ops（accepted P2） |
| admin job retry（HTTP/CLI） | `qaq-ops` event chain + tenant event/outbox | `admin.job_retry_requested/applied/failed`、`job.retry_requested` | worker 统一审计；requested 审计失败不重试；reason 不进 qaq-ops details |

## 4. 权限审计细则

至少执行以下对抗用例：

1. tenant A 身份读取 tenant B 的 Search/Fetch/Resolve/job/snapshot；
2. project A 身份读取 project B；org 维度同理；
3. 无 `global_write` 身份写 global scope；
4. 普通 Plugin 请求 admin scope 或 admin API；
5. 无/错 Bearer、过期 Claims、错误 tenant 前缀；
6. 服务间无 mTLS、错误 service identity、错误 server name；
7. 裸 SourceRef 在同 tenant/project 多匹配返回 409，只返回当前身份可见候选；
8. `insecure_dev` 在 production 或非 loopback 监听时拒绝启动；
9. qaqd 只读账号无法写事实；worker 写事务之外无第二写者；
10. metrics/trace label 不含原始 query、token、Bearer 或证书私钥。

## 5. 故障审计细则

| 注入点 | 期望结果 |
|---|---|
| qaq-index 停止/超时 | `503 index_unavailable` 或 504；无空结果、无旧快照静默兜底 |
| embedding 停止/超时/维度错误 | 503/504；不调用 index；不使用旧向量 |
| worker 停止/队列满 | 503 或 429 + Retry-After；qaqd 不写事实 |
| SQLite 锁冲突/不可用 | busy_timeout 后显式失败/重试；不静默丢事件 |
| SnapshotStore artifact 损坏 | checksum/schema/dimension 失败；旧 active 保留 |
| qaq-index 发布中崩溃 | 不暴露半加载 snapshot；重试按 tenant/fact_seq/index_version 幂等 |
| OTel collector 不可用 | JSONL trace 继续；业务请求不因 telemetry 失败而改错 |
| 配置 reload 非法 | 拒绝 reload，旧配置继续生效并记录审计 |

故障演练必须记录：注入时间、影响租户、首个错误、恢复时间、job/lease 状态、active snapshot、事件链校验结果。

## 6. 事件链审计

命令：

```bash
go test ./... -count=1 -run 'Test(EventChain|TenantChain|Outbox|Transaction)'
go run ./cmd/qaqctl --config deploy/config.example.toml verify-chain --tenant internal
```

验证：

- 公式严格为 `SHA256(payload || 0x1f || prev_hash)`；
- `prev_hash` 只在同 tenant 查找，跨租户链接非法；
- internal 历史 `entry_id/chunk_id/content_hash/SourceRef/seq/hash` 不重算；
- 事实、事件、outbox、job 状态在同一 `BEGIN IMMEDIATE` 事务提交；
- 事务回滚、进程崩溃、lease 回收不丢事件或产生重复业务效果；
- VerifyChain 输出包含 tenant、链头/链尾、校验条数与失败位置。

## 7. Snapshot 审计

命令：

```bash
go test ./... -count=1 -run 'Test(Snapshot|Checksum|Publish|Rollback|ActivePointer)'
go run ./cmd/qaqctl --config deploy/config.example.toml snapshot status --tenant internal
go run ./cmd/qaqctl --config deploy/config.example.toml snapshot rollback --tenant internal --index-version "$OLD_INDEX_VERSION"
```

验证：

- manifest 含 `tenant_id/index_version/fact_seq/schema_version/checksum/artifact_uri/created_at`；
- 发布状态严格经过 `building → artifact_written → publishing → loaded → active`；
- index 加载前校验 checksum/schema/dimension；
- 加载失败保留旧 active snapshot；
- ingest 只有对应索引 active 后才能 succeeded；
- rollback 只切 active pointer，不删除已提交事实；
- 回滚后 search/fetch/resolve 与事件链仍一致。

## 7.1 Plugin 双模式审计

- `plugin-test`：Node 单测覆盖 native/legacy 请求映射、auto 404/405 回退、治理字段、权威 context、MCP 协议与中文摘录。
- `plugin-smoke`：真实三进程 ingest 后分别调用 `v1`、`auto`、`legacy`，断言 endpoint、HTTP 200、evidence_id/source_ref 与租户/项目/策略上下文。
- `auto` 仅 404/405 回退；400/401/403/500 不静默切换协议。
- legacy 作用域如实标记为 token claims；native 使用后端权威 context。
- 静态审计校验 OpenAPI 端点、Plugin/manifest 版本一致、Plugin Host 免责声明与门禁顺序。
- Plugin 是 MCP stdio 适配器，不是 qaq-arch Plugin Host。

## 8. 供应链审计

```bash
make tools
make audit
# 等价的核心命令
go mod tidy -diff
go mod verify
.tools/bin/govulncheck ./...
```

要求：

- Go 与 CI 固定 `1.26.11`；工具版本集中在 `scripts/tools.versions.env`，本地 lock 位于 `.tools/tools.lock`。
- 新依赖必须先审批用途、许可证、维护状态、漏洞面与回滚成本。
- `go.mod/go.sum` 变化与契约/实现 diff 一起评审；禁止运行时临时拉取未 pin 工具。
- critical/high 已知漏洞清零；无法修复时阻断发布并记录例外审批。
- `govulncheck` 不是完整供应链审计；仍需审查依赖来源、CI action pin、工具二进制与构建日志。

M4-5 证据产物：

- `var/release-gate-report.json`：统一演示门命令、退出码、耗时、Git/Go/包信息；
- `var/release-evidence/go-modules.json`、`tools.versions.env`、`tools.lock`、`audit.log`；
- 交付包 `MANIFEST.json` 与 `python delivery/scripts/package.py --verify` 结果（自洽性校验，非密码学签名）；
- CI action 固定到完整 commit SHA，上传报告、证据与交付包；
- 依赖审批规则与存量直接依赖基线见 `docs/DEPENDENCY-POLICY.md`。

## 9. 审计结果分级

| 级别 | 定义 | 动作 |
|---|---|---|
| P0 | 越权/跨租户泄露、数据丢失、事件链断裂、snapshot 覆盖、静默降级、critical/high 漏洞 | 立即停止发布/canary，回滚，24 小时内给出根因与修复证据 |
| P1 | correctness 差异、幂等/重试边界缺陷、审计证据缺失 | 阻断对应里程碑退出；修复后重跑全部门 |
| P2 | 性能退化、非阻塞可观测性问题 | 记录与告警，排入后续里程碑 |

## 10. M1 审计结果（2026-12-05）

- `generate-check/check/test/race/audit/smoke`：通过。
- `govulncheck`：代码受影响漏洞为 0。
- 独立 code review：首轮 1 个 P0、6 个 P1；修复后复验 P0/P1 清单为空。
- 剩余 P2 已记录在 `docs/M1-IMPLEMENTATION-REPORT.md` 与实施计划中，不阻塞 M1 垂直切片，但进入对应里程碑前必须关闭。

## 11. M2 审计结果（2026-12-05）

- `generate-check/check/test/parity/race/audit/smoke`：通过。
- golden parity：raw pool、qualified representatives、治理元数据与正文对拍通过。
- 独立 code review：M2 P0/P1 全部关闭，当前 P0/P1 清单为空。
- 剩余 P2：resolve 指纹重定位、PolicySnapshot schema/proto 统一、golden 旋钮覆盖扩展。
- M3-3 已收口 resolve 指纹与 PolicySnapshot 三契约统一；golden 旋钮覆盖扩展仍随真实配置演进。
- 真实证书 mTLS smoke 按用户决定延后。

## 12. M3 上传切片审计结果（2026-12-05）

- `generate-check/check/test/parity/race/audit/smoke`：通过。
- 上传契约：Protobuf/OpenAPI/JSON Schema 对齐，生成物校验通过。
- 权限：跨租户、跨 actor、未授权 global 写负例失败关闭。
- 幂等/状态机：create replay、同键冲突、重复上传、未提交不可 claim、取消同步、partial + admin retry 续跑通过。
- 事件链/snapshot：上传事实与事件同事务；snapshot active 后才 succeeded；partial 发布成功事实。
- `govulncheck`：代码受影响漏洞为 0。
- 独立 code review：首轮 2 个 P1（并发写 retry 发布、tenant 路径穿越）已修复并复验；当前 P0/P1 清单为空。
- 未关闭边界：Range 断点续传、structured、artifact 清理、自动退避/dead letter/可配置 lease。

## 13. M3-2 治理切片审计结果（2026-12-05）

- `generate-check/check/test/parity/race/audit/smoke`：通过。
- runtime：同租户顺序、自定义 lease、指数退避、dead letter、admin retry 审计通过。
- 治理：feedback 投影、legacy audit-only、stale binding、regression pass/fail、rollback 版本树通过。
- entry：upsert/edit、版本冲突、supersede、崩溃重试不重复、snapshot active 后 succeeded 通过。
- 事件链/snapshot：治理事件与 job effect 同事务；entry 写事实与事件同事务；verify-chain 通过。
- `govulncheck`：代码受影响漏洞为 0。
- 独立 code review：首轮 4 个 P0/P1 与复验新增 1 个 P1 已修复；当前 P0/P1 清单为空。
- 未关闭边界：qaqctl feedback 运维、增量投影性能优化。

## 14. M3-3 契约与 resolve 审计结果（2026-12-05）

- `generate-check/check/test/parity/race/audit/smoke`：通过。
- resolve：旧 anchor 四级重定位与 quote golden 对拍通过；visibility、截断正文、空 section、fetch_handle、多匹配 200、unresolved 200 均覆盖。
- PolicySnapshot：Go/Protobuf/JSON Schema 字段、类型、必填项、默认值与 Go→Proto 投影由 `m3_policy_snapshot_parity` 锁定。
- 旧 config：迁移 golden、整数浮点写法、policy_id 保留、credit 优先级、未知字段失败关闭通过。
- `govulncheck`：代码受影响漏洞为 0。
- 独立审查：首轮 4 个 P1 与复核 P2 已修复；最终 P0/P1 为 0。
- 剩余 accepted P2：旧内部客户端 min_sim 缺省兼容、旧配置越界失败关闭、历史 golden min_sim 覆盖残余、历史空 scope 理论分歧。

## 15. M3-4 迁移与租户隔离审计结果（2026-12-05）

- `generate-check/check/test/parity/smoke/migration-drill/race/audit`：通过。
- Tenant ID：internal v1 不变；非 internal v2 避免 entry/chunk/vector 碰撞；entry_edit 真实写路径通过。
- 迁移：源库只读、SourceRef 原样保留、多租户源过滤、事件链 0x1f 校验、checkpoint 续跑与异值失败关闭通过。
- 灰度：project/scope new 关闭六条 legacy 路由；switch/rollback/clear 原子更新；SIGHUP reload 通过。
- `govulncheck`：代码受影响漏洞为 0。
- 独立复核：P0=0、P1=0。
- 剩余 accepted P2：源目录 WAL/shm 可写要求、整库 internal backfill、并发 checkpoint conflict、源额外列失败关闭、目标空库/续跑约束。

## 16. M3-5 治理元数据与审计结果（2026-12-06）

- `generate-check/check/test/parity/smoke/migration-drill/race/audit`：全部通过。
- `m3_governance_metadata_parity`：RawCandidate、Representative、worker Entry 写契约与 qaqd view/schema 对拍通过。
- 治理回归：source_type 冲突、alias/conflict 不可变、historical 不可复活、version 前置、跨租户关系、supersedes_id 全链路通过。
- 审计链：生产快照发布、qaqctl rollback、config/migration 操作均落 `qaq-ops`；internal 链逐行不变。
- trace：12 类 qaqd 端点与 reload 记录通过；query/token/正文敏感字段禁入。
- `govulncheck`：代码受影响漏洞为 0。
- 独立复核：P0=0、P1=0。
- 剩余 accepted P2：config 审计库与迁移目标库可能不同；配置文件与 applied 审计非原子；qaq-index 重启后 qaqctl rollback 预取限制；重试产生多组 activation 终态事件。

## 17. M3-6 Knowledge Profile 审计结果（2026-12-06）

- `generate-check/check/test/parity/smoke/migration-drill/race/audit`：全部通过。
- governance golden：194 个旧实现 cases 通过；默认 `/v1/retrieve` 字节不变。
- `m3_knowledge_profile_parity`：KnowledgeProfileSnapshot、RequestContext、trace 字段对拍通过。
- kprofile：三个模板加载、hash golden、严格校验、reload 原子性通过。
- qaqd：默认/显式 Profile、overlay、citation/resolve 投影、敏感字段禁入通过。
- 独立复核：P0=0、P1=0。
- 剩余 accepted P2：legacy retrieve 不投影；SIGHUP 不重建部署映射；跨 Provider reload 无事务；旧 job 哈希兼容；product_ops 规则部分空转。

## 18. M4-1 可观测性审计结果（2026-12-06）

- 范围：OTLP/HTTP + JSONL 双写、W3C trace context、三进程 admin/metrics/pprof、低基数指标、采样与告警样例。
- 契约：`m4_observability_contract` 锁定 `job_stage/stage/duration_ms/client_trace_id` 与 admin/pprof/OTel timeout schema；代表性 trace 记录通过真实 JSON Schema 校验。
- 故障：collector 500/超时不改变业务结果；JSONL 继续写入；export error 可观测；shutdown 失败只记录日志。
- 隐私：raw query/token/prompt/异常正文不进入 JSONL、OTLP 或 metrics label；权威 trace ID 不可被 body 覆盖。
- 门禁：`generate-check/check/test/parity/smoke/migration-drill/race/audit`、`go test ./...`、`go vet ./...` 全部通过。
- `govulncheck`：代码受影响漏洞 0；OTel 升级至 `v1.47.0` 修复两个已知漏洞。
- 独立审查：首轮 2 个 P1 已修复并复验；最终 P0=0、P1=0。
- 剩余 accepted P2：401/403 与 legacy 路由 HTTP 指标、JSONL 同步写吞吐、流式 ResponseWriter 接口、smoke 独立 collector/pprof-enabled 覆盖、trace ID 复用策略与 opaque `X-Trace-ID` 兼容语义。

## 19. M4-2a 运维入口审计结果（2026-12-06）

- 范围：worker `RecordOpsAudit/AdminGetJob`、qaqd admin HTTP、qaqctl Knowledge Profile/job retry、doctor、真实 mTLS smoke。
- 权限：admin HTTP Bearer + `admin:read/admin:write`；Profile 默认绑定 token tenant；worker admin RPC 仅允许 `qaqd/qaq-admin/qaqctl`，业务 GetJob/CancelJob 不放宽。
- 审计：Profile reload 与 job retry 写 `qaq-ops`；requested 审计失败阻止变更；applied 审计失败明确报告已生效；RecordOpsAudit 仅 qaqd + knowledge_profile 命名空间。
- 隐私：token 不进入日志/trace/metrics/审计；非 loopback admin URL 强制 HTTPS。
- mTLS：临时 CA + 四服务证书，三进程真实互联；admin 401/403、job read/retry、Profile reload、CLI status/reload、qaq-ops 链内容与完整性均覆盖。
- 门禁：`generate-check/check/test/parity/smoke/smoke-mtls/migration-drill/race/audit`、`go test ./...`、`go vet ./...` 全部通过；`govulncheck` 代码受影响漏洞 0。
- 独立审查：首轮 1 个 P0、5 个 P1 已修复并复验；最终 P0=0、P1=0。
- 剩余 accepted P2：SIGHUP 无 qaq-ops 审计、CLI list 磁盘/active 差异、validate base hash 与 reload overlay hash、auto-fetch hash、reload 锁跨 worker RPC、actor 归因与字符集、事件链列哈希边界。

## 20. M4-2b Config/Snapshot 运维审计结果（2026-12-06）

- 范围：config GET/validate/reload、异步 snapshot rollback、snapshot status、qaqctl config/snapshot、脱敏与证书边界。
- 权限：global config 要求 Bearer + admin scope + AllAccess；snapshot/job 读取支持 token tenant 与 AllAccess 显式租户；`qaq-ops` 拒绝；worker 单写不变。
- 并发与原子性：expected hash 在 reload 锁内校验；provider 先完整重建再原子切换；先持久化后切内存；knowledge-profile reload 不重读磁盘整份 config。
- 审计：config requested 失败不更新；applied 失败补写 `applied=true`；snapshot rollback 写 requested/completed，active==target 幂等成功。
- 隐私：GET config 返回脱敏检查视图，不可直接回灌；token/私钥/内部路径不进入 trace/metrics/审计。
- 门禁：`generate-check/check/test/parity/smoke/smoke-mtls/migration-drill/race/audit`、`go test ./...`、`go vet ./...` 全部通过；`govulncheck` 代码受影响漏洞 0。
- 独立审查：首轮 P0=0、P1=2；修复后复验 P0=0、P1=0。
- 剩余 accepted P2：snapshot history 无分页、`in_progress` 恒 null、actor 字符集、同步 RollbackSnapshot 兼容路径、持久化/切内存崩溃窗口、事件链列哈希边界、生产证书生命周期未实现。

## 21. M4-3 备份恢复审计结果（2026-12-06）

- 范围：schema v8 active pointer、qaq-index 启动恢复、在线/离线备份、verify/restore、qaqctl backup 与故障演练。
- 一致性：worker 激活后先写 pointer 再写 completed 审计；pointer/manifest 显式对账；bundle 与恢复 DB 均为 WAL mode。
- 备份安全：路径穿越/symlink 拒绝、size/SHA-256、SQLite integrity、active pointer、全部 snapshot manifest 与 upload artifact 引用校验。
- 恢复安全：默认拒绝覆盖；替换既有 DB 需 `--force --confirm-stopped`；确认前目标 DB/sidecar 不变；无关文件保留。
- 故障注入：pointer 写失败、lease 过期、embedding 失败、index/SQLite/artifact 损坏、覆盖保护与停服确认均有测试或 drill。
- 演练：RPO=0 events、RTO=946ms；恢复后 Search/Fetch/Resolve、事件链、active snapshot 与 integrity 一致。
- 门禁：`generate-check/check/test/parity/smoke/smoke-mtls/migration-drill/backup-restore-drill/race/audit`、`go test ./...`、`go vet ./...` 全部通过；`govulncheck` 代码受影响漏洞 0。
- 独立审查：首轮 P0=0、P1=1；修复后复验 P0=0、P1=0。
- 剩余 accepted P2：全量备份无增量、restore 单文件原子性、停服确认为 operator 契约、旧绝对 URI 同路径恢复、qaq-index WAL SHM 目录写权限、单 tenant orphan pointer 整体 fail-closed、Windows junction 诊断、生产证书生命周期未实现。

## 22. 审计报告模板

```text
audit_id:
commit_or_worktree:
go_version:
tool_lock:
scope（tenant/project）:
commands_and_exit_codes:
contract:
permission:
fault:
event_chain:
snapshot:
supply_chain:
open_findings（P0/P1/P2）:
evidence_paths:
rollback_drill:
decision（pass/fail/blocked）:
reviewer:
timestamp:
```

报告不得包含原始 query、token、凭据或私钥；负结果与失败命令必须保留，不得只归档通过样本。
