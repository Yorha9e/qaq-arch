# ADR：Tenant 迁移、ID 空间与旧库隔离

> generated_at：2026-12-05
> status：`accepted_for_construction`
> 范围：M3-4 tenant expand/backfill/dual-read/switch/contract 与回滚演练。
> 决策人：用户；实现：qaq-arch session。

## 1. 背景与阻塞事实

- 新架构主表已 tenant-first，但 `entries.id`、`chunks.chunk_id`、`vectors.chunk_id` 仍是全局主键。
- `content_hash/entry_id/chunk_id` 不含 tenant；两个租户写入相同内容会主键冲突，甚至跨租户覆盖 chunk/vector。
- 旧 `qaq-agent` 无 tenant 概念，且大量使用 `SELECT *`；加列后的同库会让旧二进制读失败。
- 新架构 `DB.Migrate` 会重建旧 events 表，不能直接用于仍在服务的旧库。
- 旧库包含 `gov_manifest` 与 `feedback_idempotency`，新架构没有对应运行时表。

## 2. 决策

### 2.1 租户感知 v2 ID

- `internal` 保持 v1 公式与全部历史 ID 不变。
- 非 internal 租户使用 v2 公式：

```text
content_hash_v2 = SHA256(tenant_id \x1f scope \x1f project_id \x1f path \x1f section \x1f block_idx \x1f text)
entry_id_v2     = "e_" + content_hash_v2[:24]
chunk_id_v2     = "c_" + entry_id_v2[2:]
```

- v1/v2 共用存储 schema 与全局主键；v2 通过 tenant 输入消除跨租户碰撞，不需要复合主键迁移。
- 旧库迁移始终按 v1 原值复制，不重算 internal ID。

### 2.2 物理分离 + 写冻结

- 旧库在迁移窗口内冻结为只读；旧二进制只能读旧库，不能写新库。
- 新库由 qaq-arch 创建；backfill 工具以只读方式打开旧库、以读写方式打开新库。
- 禁止用新二进制 `DB.Migrate` 直接打开仍在服务的旧库。
- dual-read 指“旧库只读 vs 新库 internal 租户”逐字段/事件链/检索对拍，不是同库双列读。
- switch 完成后旧路径进入只读兼容窗口；contract 必须单独审批。

### 2.3 legacy 表保留

- 新库增加 tenant 化的 `gov_manifest` 与 `feedback_idempotency` legacy 表。
- 迁移原样复制历史行并标记 `tenant_id='internal'`；不把这些表接入新业务写路径。
- `meta` 死表不迁移，只在报告中记录。

## 3. Expand

目标 schema version 升至 7，新增/补齐：

- `vectors.tenant_id TEXT NOT NULL DEFAULT 'internal'`；
- `upload_files.tenant_id TEXT NOT NULL DEFAULT 'internal'`；
- `gov_manifest(tenant_id, manifest_key, project_id, doc_id, head_commit, schema_version, body, updated_at)`；
- `feedback_idempotency(tenant_id, scope, key, seq)`；
- `migration_state`：阶段、租户、项目、scope、批次、游标、行数、校验和、状态、错误与时间戳。

Expand 只允许加列/加表，不删除旧列、不改历史 ID、不重算事件链。目标库若为无 tenant 列的 legacy 库则拒绝就地 expand；schema version 高于 7 时拒绝降级。

## 4. Backfill

- 只读导入 entries/chunks/vectors/relations/events/projects/gov_manifest/feedback_idempotency。
- legacy backfill 只允许 `internal`；非 internal 租户必须走 v2 ingest，不能继承旧 ID 与旧事件链。
- 源库带 `tenant_id` 时按目标 tenant 过滤，禁止把其他租户合并进 internal。
- entries 已有 `source_ref` 时原样复制，否则由旧 `path/section/block_idx` 确定性派生；其余字段原样复制。
- events 的 `seq/wall_ts/actor/payload/prev_hash/hash` 原样复制，不追加迁移事件。
- 按主键游标分批，每批一个事务；账本记录 `last_cursor/rows_done/checksum/error`。
- 重复执行幂等；已完成批次跳过，失败批次可续跑。
- 每表导入后比较源/目标行数与内容校验和；不一致失败关闭。

## 5. Dual-read 验收

- internal entries/chunks/vectors/relations/projects 逐字段一致。
- events seq 连续，按实现公式 `SHA256(payload || 0x1f || prev_hash)` 全量复算通过。
- 新库 `VerifyChain("internal")` 通过；新租户事件链独立。
- 相同 corpus 的 raw candidates / representatives 逐字对拍通过。
- 非 internal 租户写入相同内容不得影响 internal 行、chunk、vector 与检索结果。

## 6. Switch 与 Contract

- 新增独立 `[migration]` 配置，按 tenant/project/scope 解析 `legacy|dual|new`，不复用 PolicySnapshot。
- qaqd legacy sync 在 `new` 模式下失败关闭；`dual` 模式保留旧入口用于对拍。
- switch/rollback/clear 先原子更新配置并校验生效模式，失败保留旧模式；scope 不得反向压制更严格的 project/tenant 模式；Unix qaqd 通过 SIGHUP reload，Windows 重启生效。
- contract 只在 dual-read 全绿、回滚演练通过且用户单独批准后执行：移除旧同步适配/临时列，不删除事实。

## 7. 审计与证据

- 迁移操作写 `migration_state` 和报告，不写 internal events 链。
- 每阶段前后运行 `verify-chain`、快照校验与迁移 drill。
- 报告包含阶段、批次、行数、校验和、dual-read diff、回滚结果与未决项。

## 8. 验收标准

- internal 历史 ID/content_hash/SourceRef/seq/hash 逐字不变。
- 非 internal 相同内容使用不同 v2 ID，跨租户零覆盖。
- 旧库迁移期间保持只读，旧二进制读路径不被打断。
- backfill 幂等、可续跑、失败保留旧状态。
- dual-read 与检索 parity 全绿才允许 switch。
- rollback 不删事实、不重算历史链，旧模式可恢复。
