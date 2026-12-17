# QAQ 备份与恢复 Runbook

> generated_at：2026-12-06
> status：M4-3 verified
> 适用范围：单机 SQLite/WAL、snapshot artifacts、upload artifacts 与 active snapshot 指针。

## 1. 备份内容

一个 backup bundle 包含：

```text
<backup>/
  manifest.json
  qaq.db
  snapshots/...
  uploads/...
```

- `qaq.db` 是 SQLite 一致快照，包含 facts、jobs、events、snapshot manifests 与 `active_snapshots`。
- `snapshots/` 与 `uploads/` 保存不可变 artifact。
- `manifest.json` 记录每个文件的相对路径、size 与 SHA-256。
- 不包含配置、token、私钥、日志或本机路径。

## 2. 在线备份

在线备份允许 worker 继续写入：

```bash
qaqctl --config deploy/config.toml backup create \
  --output /path/to/backup \
  --mode online
```

实现使用 SQLite `VACUUM INTO` 获取事务一致快照，然后复制不可变 artifact。恢复点是 `VACUUM INTO` 完成时的数据库状态。

## 3. 离线备份

离线备份必须先停止 qaqd、qaq-worker、qaq-index：

```bash
qaqctl --config deploy/config.toml backup create \
  --output /path/to/backup \
  --mode offline \
  --confirm-stopped
```

工具会 checkpoint/truncate WAL 后复制数据库。`--confirm-stopped` 是 operator 契约；不得在服务运行时省略。

## 4. 校验

```bash
qaqctl backup verify --backup /path/to/backup
```

校验项：

- manifest schema 与路径安全；
- 文件 size/SHA-256；
- SQLite `PRAGMA integrity_check`；
- active snapshot 与 manifest/artifact 一致性。

## 5. 恢复

恢复前必须停止所有 QAQ 服务，并先校验 bundle：

```bash
qaqctl backup verify --backup /path/to/backup
qaqctl backup restore \
  --backup /path/to/backup \
  --database /restored/qaq.db \
  --snapshot-root /restored/snapshots \
  --upload-root /restored/uploads
```

- 默认拒绝覆盖既有数据库或非空 artifact root。
- 确认需要覆盖时才加 `--force`；覆盖既有数据库或其 `-wal/-shm` 还必须加 `--confirm-stopped`。
- `--force --confirm-stopped` 会替换目标数据库并清理其陈旧 `-wal/-shm`；除数据库 sidecar 外，工具不会删除无关文件，只覆盖 bundle 内的相对路径。
- bundle 与恢复后的数据库均为 WAL mode；snapshot/upload artifact URI 使用相对路径，恢复到新目录后仍可定位。

## 6. 启动顺序

1. 启动或恢复 `qaq-worker`，完成 schema migration。
2. 启动 `qaq-index`；进程只读打开 SQLite，恢复 `active_snapshots` 并加载 artifact。SQLite WAL 模式需要 index 对数据库目录有创建 `-shm` 的写权限，即使业务连接本身是只读。
3. 启动 `qaqd`。
4. 运行 `qaqctl doctor`、`verify-chain` 与 Search/Fetch/Resolve 探针。

如果 active pointer 或 artifact 损坏，`qaq-index` 启动失败，不会静默退化为空索引。

## 7. 演练与 RPO/RTO

```bash
make backup-restore-drill
```

演练覆盖：

- 在线备份与 verify；
- qaq-index kill/restart 后 active snapshot 自动恢复；
- 恢复到新路径并重启三进程；
- Search/Fetch/Resolve、internal/qaq-ops 事件链与 SQLite integrity；
- artifact 与 database 同长度 checksum 篡改负例；
- restore 默认拒绝覆盖、`--force --confirm-stopped` 成功替换；
- offline 缺少确认、qaq-index 面对损坏 active artifact 时失败关闭；
- 输出 `var/backup-restore-drill-report.json`，记录 RPO events、RTO ms/seconds、恢复点 event seq 与 active index version。

## 8. 当前边界

- 备份为全量复制，暂无增量、保留策略或对象存储。
- 生产证书生命周期、秘密管理与异地灾备不属于本 runbook。
- 旧版本数据库若保存绝对 artifact URI，必须恢复到原路径；M4-3 起新写入使用相对 URI。
- qaq-index 的 WAL 只读连接仍需要数据库目录的 `-shm` 写权限；完全只读挂载需另行使用 immutable 快照或本机副本。
- 单个 tenant 的 orphan/divergent active pointer 会使 qaq-index 整体失败关闭，这是当前有界 blast radius。
- Windows junction/reparse point 仍可能得到不直观诊断，当前失败关闭。
- RPO/RTO 数字来自真实演练，不代表生产 SLA。
