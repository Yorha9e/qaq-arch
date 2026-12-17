# M4-2b 实施报告：Config/Snapshot Admin API 与证书边界

> generated_at：2026-12-06
> status：verified
> 范围：完整 config 文档 API、异步 snapshot rollback、admin snapshot status、qaqctl 扩展、真实 mTLS smoke 与生产证书管理边界。
> 不在本轮范围：生产证书签发/轮换/吊销实现、M4-3 备份恢复、M4-4 容量压测、M4-5 发布门。

## 1. 目标与基线

- 在不破坏 worker 单写、qaqd 只读、租户隔离与默认 retrieve golden 的前提下，补齐 M4-2b 运维闭环。
- 基线：`master@2f453d1`；M3-5/M3-6/M4-1/M4-2a 与本轮改动均在工作树，未 commit、未 push。
- snapshot rollback 采用用户批准的异步 Job 语义，保持 OpenAPI `202 JobStatus`。

## 2. Config 文档 API

### 2.1 端点与权限

- `GET /v1/admin/config`
- `POST /v1/admin/config/validate`
- `POST /v1/admin/config/reload`
- 要求 Bearer + `admin:read/admin:write` + `AllAccess`；config 是全局部署配置。
- GET 返回脱敏检查视图，不是可直接回灌的 reload 候选；reload 必须提交完整未脱敏 TOML。

### 2.2 Hash 与热更新边界

- `config_hash` 为已完成默认值展开与校验的 Config 规范化 JSON SHA-256，忽略注释与格式差异。
- 仅允许热更新 `[policy]`、`[knowledge_profile]`、`[migration]`。
- listener、auth、TLS、storage、snapshot、upload、embedding、legacy_sync、worker、index、observability 等段必须保持不变，否则 validate 返回 `immutable_field`。
- policy/profile provider 在发布前完整重建；任一构建失败则旧 provider 保留。
- knowledge-profile reload 只重建 active config 对应的 provider，不再重读磁盘整份 deployment config，避免绕过 config 审计与 expected-hash 并发控制。

### 2.3 持久化与审计

- reload 顺序：候选校验 -> expected hash 校验 -> `config.reload_requested` -> 同目录临时文件 fsync/rename -> 原子切换内存 -> `config.reload_applied`。
- requested 审计失败不落盘、不切换；持久化失败保留 active；applied 审计失败返回 `reload_applied=true`，并补写带 `applied=true` 的 failed 事件。
- SIGHUP 仍只写 JSONL/OTel trace，不写 qaq-ops；trace 现包含 old/new config hash 与 source。
- `RecordOpsAudit` 仅允许 qaqd，事件白名单为 `knowledge_profile.*` 与三个 `config.reload_*` 事件。

## 3. Snapshot Admin API 与异步 Job

### 3.1 状态

- `GET /v1/admin/snapshot?tenant=...`
- active 来自 qaq-index，history 来自 worker 的持久化 manifest 列表。
- 默认绑定 token tenant；`AllAccess` 可显式选择租户；`qaq-ops` 拒绝。
- `in_progress` 当前恒为 `null`：现有 rebuild 是同步 RPC，没有进行中快照状态源。

### 3.2 回滚

- `POST /v1/admin/snapshot/rollback` 返回 `202 JobStatus`。
- 新增 `JOB_TYPE_SNAPSHOT_ROLLBACK` 与强类型 payload。
- 幂等 key 由 tenant/target/expected-active/reason 规范 JSON SHA-256 派生。
- job 路径：`committed -> validating -> indexing -> succeeded`；保留失败、dead letter、admin retry。
- worker 校验 manifest/artifact checksum 后调用 `ActivateSnapshot`，只切 active pointer，不删除事实。
- 若激活已成功但 job 结果未落盘，重试发现 active==target 时按幂等成功处理。
- 同步 `RollbackSnapshot` RPC 保留为内部兼容路径；admin HTTP 与新 CLI 统一走异步 Job。
- `GET /v1/admin/jobs/{job_id}` 新增可选 `tenant`，支持 AllAccess 跨租户轮询；业务 GetJob/CancelJob 不放宽。

## 4. qaqctl

新增/调整：

```text
qaqctl config reload --file PATH [--expected-config-hash HASH]
qaqctl snapshot status [--tenant ID]
qaqctl snapshot rollback --tenant ID --index-version ID \
  [--expected-active-index-version ID] [--reason TEXT] [--wait]
```

- config reload 未显式给 hash 时先 GET active config，再 POST reload；服务端仍做锁内 expected-hash 校验。
- snapshot status/rollback 改走 admin HTTP，复用 Bearer、scope、租户解析与审计。
- `--tenant` 默认留空，由服务端按 token tenant 解析；`--wait` 轮询 admin job 并保留完整原始 JobStatus。

## 5. 生产证书边界

- 新增 `docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。
- 明确当前已实现：文件式 mTLS、service identity、doctor 链/EKU/有效期检查、真实临时证书三进程 smoke。
- 明确未实现：CA/签发、自动轮换、吊销、秘密管理器、运行中证书热加载、跨主机信任分发。
- `tls.*` 不可热更新；替换证书文件后需要滚动重启。

## 6. 验证证据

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
bash scripts/check.sh race
bash scripts/check.sh audit
python scripts/audit_static.py
go test ./... -count=1
go vet ./...
```

- `govulncheck ./...`：代码受影响漏洞 0。
- 默认 `/v1/retrieve` golden 不变。
- mTLS smoke 覆盖 config GET/validate/reload、CLI reload、stale hash 409、immutable 字段拒绝、snapshot status、async rollback、missing target job failed、qaq-ops 链、doctor、admin 401/403 与跨租户负例。
- 独立审查首轮 P0=0、P1=2；修复后复验 P0=0、P1=0。

## 7. 审查纠偏

- **P1**：knowledge-profile reload 曾重读磁盘整份 config，绕过 config 审计与 expected hash；已改为仅从 active config 重建 provider。
- **P1**：snapshot rollback job result 不符合 `JobResult` schema；已扩展 schema，并增加真实 JSON Schema 校验测试。
- **P2**：补齐 config 脱敏、AllAccess 契约说明、trace hash 字段、CLI 默认租户、跨租户 job 轮询、applied 审计失败语义与 smoke 负例。
- **P2**：脱敏 GET 视图明确标注不可直接回灌；脱敏保留 CRLF 行尾。

## 8. 已知边界

- config 采用“先持久化、后切内存”；进程在两步之间崩溃时，重启后采用新配置，崩溃前进程继续旧 active，retry 可收敛。
- reload 锁覆盖 worker 审计 RPC；worker 慢时会阻塞并发 reload/SIGHUP。
- snapshot history 当前无 limit/分页，随 ingest 次数线性增长；M4-3/性能阶段再决定是否加游标。
- `SnapshotStatus.in_progress` 恒为 `null`，当前没有进行中快照状态源。
- qaq-ops actor 正则比 token subject 校验严格；含 `@` 等字符的 subject 可能收到 `actor is invalid`，沿用 M4-2a accepted P2。
- 同步 `RollbackSnapshot` RPC 仍保留作为兼容路径，与异步 job 共用审计事件名；后续下线需单独审批。
- 事件链 hash 仍未覆盖 `events.actor/wall_ts` 列。
- 生产证书生命周期、备份恢复、容量压测与发布门未完成，不能宣称生产就绪。

## 9. 产物索引

- `internal/config/config.go`、`internal/config/toml.go`：Parse/Hash/ValidateReload/原子写/脱敏。
- `internal/qaqd/config_reload.go`：config runtime、候选预构建、原子切换、admin handler。
- `internal/qaqd/snapshot_admin.go`：snapshot status/rollback admin handler。
- `internal/worker/snapshot.go`、`internal/worker/runner.go`：manifest 列表、异步 rollback 执行与幂等。
- `cmd/qaqctl/config_reload.go`、`cmd/qaqctl/commands.go`：CLI config reload 与 snapshot admin 命令。
- `api/proto/qaq/worker/v1/worker.proto`、`api/openapi/openapi.json`、`api/schemas/job.schema.json`：契约。
- `scripts/smoke-mtls.sh`：真实证书端到端证据。
- `docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`：证书生命周期边界与 runbook。
