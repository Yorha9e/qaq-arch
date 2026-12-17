# M3-5 实施报告：治理元数据与审计收口

> generated_at：2026-12-06
> status：`verified / p0_p1_clear`
> 范围：只修改 `qaq-arch/`；未修改 `qaq-agent/` 生产代码、配置或历史结果；未 commit、未 push。

## 1. 目标

- 冻结治理元数据矩阵，并让契约审计自动守住字段、默认值、枚举与可见性。
- 修复 ingest / entry 写路径中治理元数据被幂等吞掉、version/source_type 口径漂移。
- 补齐写操作、配置变更、admin 操作、迁移操作与 qaqd trace 的审计证据。
- 保证 internal 历史事件链不被迁移审计修改。
- 为 M3-6 Knowledge Profile Phase 0/A 提供稳定治理与审计基线。

## 2. 关键决策

- alias/conflict 采用最小闭环：既有 entry ID 不可原地修改或删除；同内容变更返回 409，新增 entry 可设置。
- source_type 请求与 frontmatter 同时设置必须一致；事件记录最终落库值。
- 新 entry 可声明初始版本；既有 entry 的 payload version 是期望当前版本，服务端负责 supersede 递增。
- 运维审计复用 events 哈希链，使用独立 `qaq-ops` tenant；不新建第二套审计链。
- qaqd 只读进程通过 JSONL/OTel trace 记录请求与 reload，不直接写事实库。
- raw `folded_into` 记录代表项 chunk_id；representative 的 `folded_into` 保持 null。
- resolve 继续不暴露 canonical/alias/conflict，但补齐实际 `supersedes_id`。

## 3. 已实现

### 3.1 治理矩阵与契约门禁

- 新增 `docs/GOVERNANCE-METADATA-MATRIX.md`，冻结十个治理字段的来源、默认值、可见性、写入方、审计方与负例。
- 新增 `m3_governance_metadata_parity`：
  - Protobuf `RawCandidate/Representative` 与 JSON Schema 字段集、required、类型一致；
  - worker `Entry` 写契约与 `job.schema.json#/$defs/EntryWrite` 字段集、required、类型、枚举一致；
  - qaqd view JSON 字段集与 schema 一致；
  - status/source_type/anchor_state 枚举一致；
  - status/source_type/version/alias/conflict/conflict_with 默认值一致；
  - folded_into nullable 语义保持。
- `scripts/audit_static.py` 强制矩阵文档存在且包含全部治理字段。

### 3.2 ingest / entry 治理写路径

- `alias_of/conflict_with` 贯通 Markdown frontmatter、EntryWrite、Protobuf、OpenAPI/JSON Schema、qaqd 与 worker。
- 同内容 alias/conflict 变更返回 409，不再被幂等分支静默吞掉。
- 关系目标必须同 tenant/project/scope；不存在或跨域失败关闭。
- source_type 可原位更新，事件值与事实行一致。
- version 前置条件生效；frontmatter version 仅首次入库生效；entry 写使用文档级 max version 分配新版本。
- historical 内容不能被 ingest 或 entry_upsert 原地复活，返回 409；entry edit 未携带治理关系时继承旧值。
- ingest 事件补充治理字段并写 outbox；entry 事件补充 status/source_type/alias/conflict。
- index 忽略自指 alias/duplicate，避免生成 `canonical_id == entry_id`。

### 3.3 resolve 元数据

- `entries.supersedes_id` 进入 index Item、artifact、Representative、fetch evidence、resolve 与 legacy entries 视图。
- Representative Protobuf 增加 additive `supersedes_id`，JSON Schema 与 qaqd view 同步。

### 3.4 运行时审计链

- 新增 `store.OpsTenantID` 与 `AppendOpsEventTx`，复用现有 events 哈希链。
- 生产快照发布、rebuild、rollback 统一在激活前写 `snapshot.activation_requested`，成功写 completed，失败写 failed；审计失败不激活。
- qaqctl snapshot rollback 改走 worker，index 直接激活仅允许 worker service identity。
- snapshot rebuild 的 build/write/manifest 失败写 `snapshot.rebuild_failed`。
- migration switch/rollback/clear 增加 actor，记录 requested/applied/failed；requested 审计失败不改配置。
- migration expand/backfill/verify 记录 started/completed/failed 到 `qaq-ops`；internal 链不变。
- qaqd 12 类关键端点接入 JSONL/OTel trace，SIGHUP reload 成功与失败均记录。
- trace 可关联 request/trace/tenant/project/actor/policy/job/index/snapshot；敏感原文禁入。

## 4. 已验证证据

已执行并通过：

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

- migration drill：expand/backfill/verify/switch/rollback/clear/contract-plan 通过；源库校验和不变；internal 事件逐行不变；`qaq-ops` 链 seq/hash 连续。
- smoke：治理字段、representative `folded_into=null`、`supersedes_id`、12 类 trace、敏感字段禁入、生产快照 requested/completed 审计通过。
- 独立审查：首轮发现 4 个 P1 与若干 P2，修复后两路复核均为 P0=0、P1=0。
- `govulncheck`：代码受影响漏洞为 0。
- 报告：`var/migration-drill-report.json`。

## 5. 已知边界

- 配置文件和 SQLite 审计不是单一分布式事务；applied 审计失败时配置可能已修改，但会记录 failed。
- 配置变更审计写当前 `storage.path`，迁移阶段审计写目标库；两者可能是不同 SQLite 文件，跨库关联留待 M4 运维设计。
- 进程在 started/requested 后、terminal 事件前崩溃，会留下未闭合审计记录；恢复扫描器留待后续。
- alias/conflict 不支持原地编辑或清空；需要新建 entry 或未来独立关系编辑 job。
- qaq-index 重启后 qaqctl rollback 的索引内存预取可能失败；worker/manifest 路径本身可恢复，预取降级留待后续。
- 生产激活重试会成对追加 requested/failed 或 requested/completed，属于可读性噪声，不影响审计完整性。
- qaqd Windows 环境未实际发送 SIGHUP；reload trace 通过同一路径测试，Unix 接线已编译。
- 真实证书、OTLP exporter、备份恢复、容量压测仍属于 M4。

## 6. 产物索引

- `docs/GOVERNANCE-METADATA-MATRIX.md`
- `internal/contractaudit/governance_metadata.go`
- `internal/ingest/governance_write_path_test.go`
- `internal/store/audit.go`
- `internal/qaqd/trace.go`
- `internal/migration/audit_test.go`
- `cmd/qaqctl/migration_switch_audit_test.go`
- `scripts/migration-drill.sh`
- `scripts/smoke.sh`
- `var/migration-drill-report.json`

## 7. 下一步

1. 进入 M3-6 Knowledge Profile Phase 0/A。
2. Phase 0 先移植 credit/signals/liveness 纯函数与 golden，不改变在线召回。
3. M4 再处理跨库审计关联、未闭合审计恢复、qaqctl rollback 预取降级与真实证书/容量加固。
