# M3-4 实施报告：Tenant 迁移、ID 隔离与灰度回滚

> generated_at：2026-12-05
> status：`verified / p0_p1_clear`
> 提交：`feb26d6605ebc5adc2d0317d903edf7bf189c2c2`（M3-1～M3-4 收口）
> 范围：只修改 `qaq-arch/`；未修改 `qaq-agent/` 生产代码、配置或历史结果；已 commit，未 push。

## 1. 目标

- 建立 internal 历史数据保护清单与可审计迁移状态机。
- 实现 expand/backfill/dual-read/switch/rollback/contract-plan。
- 保证新租户完全隔离，且 internal 历史 ID/hash/seq/SourceRef 不重算。
- 提供可重复演练与审计证据。

## 2. 关键决策

- internal 保持 v1 `content_hash/entry_id/chunk_id`；非 internal 使用 tenant-aware v2，避免全局主键碰撞。
- 旧库物理隔离 + write freeze；迁移工具始终只读打开旧库，禁止同库 expand。
- `gov_manifest` 与 `feedback_idempotency` 作为 tenant 化 legacy 表保留；`meta` 不迁移。
- `[migration]` 是独立部署配置，按 tenant/project/scope 解析 `legacy|dual|new`，不进入 PolicySnapshot。
- contract 只生成准入计划；移除旧路由/旧列必须单独审批。

## 3. 已实现

### 3.1 Tenant ID 与 schema expand

- 新增 `internal/tenant/`，统一 v1/v2 ID 规则。
- Markdown ingest 与 entry upsert/edit 使用 tenant-aware ID。
- schema 升至 v7：新增 `vectors.tenant_id`、`upload_files.tenant_id`、legacy 表与 `migration_state`。
- 生产写入显式填写 vectors/upload_files tenant；index builder join 增加 tenant 谓词。
- 新增跨租户同内容写入隔离测试。

### 3.2 Backfill 与 dual-read

- 新增 `internal/migration/`：Expand、Backfill、Verify、Status。
- 按源表 rowid 游标分批，每批一个目标写事务；数据、批次与 checkpoint 原子提交。
- checkpoint CAS 防并发覆盖；已存在但内容不同的目标行失败关闭。
- entries 已有 SourceRef 时原样复制，否则由旧 path/section/block 派生；ID/hash/seq/payload/prev_hash/hash 原样复制。
- checksum 覆盖字段名、类型、长度与值；Verify 对拍全部表并调用 `store.VerifyChain`。
- 迁移不追加 internal events。

### 3.3 灰度与回滚

- 新增 `internal/migrationflag/` 与 `[migration]` 配置。
- qaqd legacy sync 在 `new` 模式失败关闭；`dual` 保留旧入口。
- `qaqctl migration switch/rollback/clear` 原子更新配置，临时文件通过 `config.Load` 与生效模式校验后替换。
- scope 不得反向压制 project/tenant 的更严格模式；无关 project 的 scope 覆盖不会阻断切换。
- `qaqctl migration contract-plan` 只输出准入步骤，不执行破坏性操作。

### 3.4 演练与证据

- 新增 `scripts/migration-drill.sh` 与 `make migration-drill`。
- drill 使用合成旧库跑 expand→backfill→verify→status→switch→rollback→clear→switch→contract-plan。
- 断言源库文件校验和不变、8 张表 matched、事件链通过、配置切换/回滚正确。
- 报告：`var/migration-drill-report.json`。

## 4. 独立审查与修复

首轮审查发现 1 个 P0、6 个 P1 与若干 P2，已修复：

- entry_edit 使用 tenant-aware v2 哈希，补真实 upsert/edit 跨租户隔离测试。
- legacy sync 在门禁前从 scope 归一化 project，project/scope 级 new 覆盖全部旧路由。
- switch 临时配置校验生效模式；scope 覆盖冲突时拒绝且保留原文件。
- 多租户源库按 tenant 过滤，禁止把其他租户合并进 internal。
- 源已有 SourceRef 原样复制；缺列才派生。
- Expand 拒绝就地改造 legacy 库；Migrate 拒绝未来 schema 降级。
- legacy backfill 只允许 internal；新租户必须走 v2 ingest。
- chunk 写入/状态更新补 tenant 谓词；配置更新保留权限并支持行尾注释。
- qaqd 支持 SIGHUP 原子 reload migration 配置；Windows 通过重启生效。

## 5. 验证证据

```text
go test ./internal/... ./tests/parity -count=1
go test ./internal/migration ./internal/migrationflag ./cmd/qaqctl -count=1
bash scripts/migration-drill.sh
```

- 内部全量测试、迁移库/开关/CLI 测试通过。
- 最终 `generate-check/check/test/parity/smoke/migration-drill/race/audit` 全门禁通过。
- `govulncheck`：代码受影响漏洞为 0。
- 独立复核：P0=0、P1=0；剩余 P2 为已记录的运维/兼容边界。

## 6. 已知边界

- 工具保证自身只读打开源库；全局 write freeze 仍需运维流程执行。SQLite RO 打开 WAL 库时可能创建 `-shm/-wal`，源目录需可写。
- 当前 backfill 迁移整库 legacy corpus，`migration_state.project_id/scope` 为空，尚不支持按项目/scope 过滤。
- 目标租户应为空库或从 checkpoint 续跑；不支持迁移期间与活写入双写。
- 并发 Backfill 失败方返回 checkpoint conflict，需要重新执行；未实现租约等待。
- legacy backfill 只允许 internal；非 internal 租户必须走 v2 ingest，不能继承旧 ID 与旧事件链。
- qaqd 在 Unix 支持 SIGHUP reload migration 配置；Windows 需重启 qaqd 生效。
- contract 尚未执行，旧同步适配仍保留一个发布周期。

## 7. 下一步

1. 进入 M3-5 治理元数据与审计收口。
2. 收敛 canonical/alias/conflict/anchor/status/version/date/source_type 全链路一致性。
3. 补迁移操作、配置变更与 admin 操作的审计证据。
4. M3-5 通过后进入 M3-6 Knowledge Profile Phase 0/A。

## 8. 产物索引

- `docs/ADR-TENANT-MIGRATION.md`
- `internal/tenant/`
- `internal/migration/`
- `internal/migrationflag/`
- `cmd/qaqctl/migration.go`
- `cmd/qaqctl/migration_switch.go`
- `scripts/migration-drill.sh`
- `var/migration-drill-report.json`
