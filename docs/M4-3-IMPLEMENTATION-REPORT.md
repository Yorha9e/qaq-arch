# M4-3 实施报告：备份恢复、Active Snapshot 持久化与故障演练

> generated_at：2026-12-06
> status：verified
> 范围：schema v8 active snapshot pointer、qaq-index 启动恢复、SQLite/WAL 与 artifact 备份、qaqctl backup、故障演练与 RPO/RTO。
> 不在本轮范围：增量备份/保留策略、生产证书生命周期、M4-4 容量压测、M4-5 发布门。

## 1. 目标与基线

- 在不破坏 worker 单写、qaqd 只读、租户隔离与默认 retrieve golden 的前提下，补齐可验证的备份恢复闭环。
- 基线：`master@2f453d1`；M3-5/M3-6/M4-1/M4-2a/M4-2b 与本轮改动均在工作树，未 commit、未 push。
- 用户批准的核心约束：active pointer 以 SQLite 为事实源；备份先 verify 再 restore；默认拒绝覆盖；新基础设施必须有用途、运维成本与回滚路径。

## 2. Active Snapshot 持久化

### 2.1 Schema v8

- 新增 `active_snapshots` 表：`tenant_id`、`index_version`、`fact_seq`、`checksum`、`artifact_uri`、`activated_at`。
- `SetActiveSnapshot` 在写事务中验证 manifest 存在且内容一致后发布 pointer。
- `GetActiveSnapshot/ListActiveSnapshots` 显式校验 pointer 与 manifest 一致；orphan/divergence 返回包含 tenant 的错误。
- schema version 从 7 升到 8；migration expand、future-schema 拒绝与 drill 断言同步更新。

### 2.2 Worker 发布顺序

- index 激活响应校验通过后，worker 先调用 `SetActiveSnapshot`，再写 `snapshot.activation_completed` 审计。
- pointer 写失败记录 `snapshot.activation_failed`，job 不进入 succeeded；重试可收敛。
- rollback 的 active==target 幂等路径也会补写 pointer，确保重试修复缺失 pointer。

### 2.3 Index 启动恢复

- qaq-index 启动时只读打开 SQLite，读取全部 active pointers。
- 对缺失 DB 或 pre-v8 schema 做有界等待；pointer/artifact 损坏快速失败关闭。
- 恢复过程校验 artifact 路径、checksum、schema、dimension，并更新 index loaded 状态。
- snapshot/upload artifact URI 改为相对路径，支持恢复到新目录；旧绝对 URI 在同路径恢复下仍兼容。

## 3. Backup Bundle

### 3.1 布局与 Manifest

```text
<backup>/
  manifest.json
  qaq.db
  snapshots/...
  uploads/...
```

- manifest 记录 schema version、created_at、mode、数据库 size/SHA-256、artifact 相对路径/size/SHA-256、active snapshots 与总字节数。
- 新增 `api/schemas/backup.schema.json` 与 contract audit。

### 3.2 Create

- online：SQLite `VACUUM INTO` 生成一致快照，再复制不可变 artifact。
- offline：要求 `--confirm-stopped`，checkpoint/truncate WAL 后复制。
- staged DB 在 hash/manifest 前强制 WAL mode，bundle 内不存在 `-wal/-shm` sidecar。
- snapshot/upload root 不存在时按空目录处理。
- 输出目录必须不存在或为空；staging 成功验证后才发布，失败清理半成品。

### 3.3 Verify

- 拒绝绝对路径、`..`、反斜杠、重复路径、未列出文件与 symlink escape。
- 校验文件 size/SHA-256 与 SQLite `PRAGMA integrity_check`。
- 校验 active pointer/manifest 一致。
- 校验全部 `snapshot_manifests` 与 `upload_files` artifact 引用都存在且 checksum 匹配。
- 要求 schema v8；pre-v8 返回明确错误。

### 3.4 Restore

- 先完整 verify，再写临时目标并 rename。
- 默认拒绝既有 DB、非空 artifact root 与已存在 bundle 文件。
- `--force` 才覆盖 bundle 路径；替换既有 DB 或 sidecar 还必须 `--confirm-stopped`。
- 未确认时目标 DB/`-wal`/`-shm` 完全不变；确认后仅清理该 DB 的陈旧 sidecar，其他无关文件保留。
- 恢复后再次执行 integrity check，并验证 active pointer 可读。
- restore 为单文件级原子性，不是跨 DB/artifacts 的多文件事务。

## 4. qaqctl

```text
qaqctl backup create --config PATH --output DIR [--mode online|offline] [--confirm-stopped]
qaqctl backup verify --backup DIR
qaqctl backup restore --backup DIR --database PATH --snapshot-root PATH --upload-root PATH [--force] [--confirm-stopped]
```

- 参数错误返回 `bad_request`；目标存在/非空返回 `conflict`；bundle 校验失败返回 `validation_failed`；真正内部故障才返回 `internal`。
- 本地文件操作不经过 admin HTTP，不扩大远程攻击面。

## 5. 故障演练与证据

`scripts/backup-restore-drill.sh` 覆盖：

- 三进程 ingest 后在线备份与 verify；
- qaq-index kill/restart 后 active snapshot 自动恢复；
- 恢复到新路径并重启三进程；
- Search/Fetch/Resolve、internal/qaq-ops 事件链与 SQLite integrity；
- artifact 与 database 同长度 byte flip，断言错误包含 `checksum`；
- restore 默认拒绝覆盖、`--force --confirm-stopped` 成功替换；
- offline 缺少确认拒绝；
- qaq-index 面对损坏 active artifact 失败关闭。

最终实测：

- RPO：0 events
- RTO：946ms
- `integrity_check`：ok
- 报告：`var/backup-restore-drill-report.json`

Go 测试另覆盖 pointer 写失败、lease 过期重新 claim、embedding 失败不发布 snapshot、snapshot/upload artifact 物理 containment。

## 6. 验证门禁

最终工作树实际执行并通过：

```text
gofmt / git diff --check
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

- `govulncheck ./...`：代码受影响漏洞 0。
- 默认 `/v1/retrieve` golden 不变。
- 独立审查首轮 P0=0、P1=1；修复后复验 P0=0、P1=0。

## 7. 审查纠偏

- **P1**：restore `--force` 曾直接删除目标 DB sidecar 且无停服确认；已增加 `ConfirmStopped`/CLI `--confirm-stopped`，未确认时目标完全不变，runbook 同步。
- **P2**：drill 篡改仅触发 size 检查；改为同长度 byte flip 并断言 checksum 错误。
- **P2**：qaq-index 对缺失 DB/pre-v8 曾直接退出；改为有界等待，pointer 损坏快速失败。
- **P2**：verify 曾漏检非 active snapshot 与 upload artifact；已覆盖全部引用。
- **P2**：active pointer reader 曾静默忽略 pointer 字段；现已显式对账并返回租户错误。
- **P2**：备份错误曾全部映射 internal；已引入 sentinel 错误与 CLI 语义映射。
- **P2**：`VACUUM INTO` 曾产生 delete journal mode；现已在 hash 前强制 WAL。
- **P2**：worker artifact 读取曾只做词法 containment；现增加 EvalSymlinks 与 regular-file 检查。
- **P2**：drill 曾只覆盖正例；已补覆盖保护、offline 确认与 fail-closed 启动负例。

## 8. 已知边界

- 备份为全量复制，暂无增量、保留策略或对象存储。
- restore 为单文件级原子性，不是跨 DB/artifacts 的多文件事务。
- offline backup 与 restore `--confirm-stopped` 是 operator 契约，工具无法可靠判断所有进程已停。
- qaq-index 的 WAL 只读连接仍需要数据库目录的 `-shm` 写权限；完全只读挂载需 immutable 快照或本机副本。
- 单个 tenant 的 orphan/divergent active pointer 会使 qaq-index 整体失败关闭，这是当前有界 blast radius。
- 旧版本 DB 若保存绝对 artifact URI，运行时仍需恢复到原路径；M4-3 起新写入使用相对 URI。
- Windows junction/reparse point 在 snapshot root 中仍可能得到不直观诊断，当前失败关闭。
- 生产证书生命周期、容量压测与发布门未完成，不能宣称生产就绪。

## 9. 产物索引

- `internal/store/schema.go`、`internal/store/active_snapshot.go`：schema v8 与 pointer store。
- `internal/worker/snapshot.go`、`internal/worker/uploads.go`、`internal/worker/upload_process.go`：pointer 发布、相对 URI 与物理 containment。
- `internal/indexserver/server.go`、`cmd/qaq-index/main.go`：启动恢复与有界等待。
- `internal/backup/`、`api/schemas/backup.schema.json`：备份核心与 manifest 契约。
- `cmd/qaqctl/backup.go`：backup CLI。
- `scripts/backup-restore-drill.sh`：RPO/RTO 与负例演练。
- `docs/BACKUP-RESTORE.md`：operator runbook。
