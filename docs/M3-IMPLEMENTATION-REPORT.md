# M3 实施报告：两段式上传第一切片

> generated_at：2026-12-05
> status：`m3_upload_slice_verified / m3_in_progress`
> 范围：`qaq-arch/`；未修改 `../../qaq-agent/` 生产代码、配置、prompt、credit 或历史结果。
> Git：从 `29b53bc` 开始的未提交工作树；本报告不代表已发布或 M3 全部完成。

## 1. 目标

在已冻结的三进程架构内闭合第一条真实写路径：

```text
qaqd create/upload/commit
  → qaq-worker 原子创建 upload session + 预留 upload_commit job
  → worker 校验 artifact → normalize → ingest → snapshot active
  → job/session succeeded
```

本轮不重开架构，不引入对象存储、消息队列或分布式基础设施。

## 2. 已完成

### 2.1 契约冻结

- 对外新增并实现：
  - `POST /v1/uploads`
  - `PUT /v1/uploads/{upload_id}/files/{file_id}`
  - `POST /v1/uploads/{upload_id}/commit`
  - `GET /v1/uploads/{upload_id}`
- 对内新增 `WorkerCommand`：
  - `CreateUploadSession`
  - `UploadFile`
  - `CommitUpload`
  - `GetUploadSession`
- `UploadCommitPayload` 统一为 `upload_id + manifest_sha256`，删除与 JSON Schema 不一致的正文/artifact 字段。
- `UploadSession` 增加 `manifest_sha256`、可选 metadata/fact_seq/index_version。
- M3-1 上传格式冻结为 `md/text`；`structured` 不在本轮契约内。
- 新增策略旋钮 `upload_max_total_bytes`，默认 128MiB；单文件硬传输上限 32MiB，单会话最多 100 个文件。

### 2.2 存储与状态机

- 新增 `upload_sessions`、`upload_files`，schema version 升至 5。
- create 在同一 `BEGIN IMMEDIATE` 事务中写 session、files、预留 job、event、outbox。
- 文件校验成功后按 `created → uploading → uploaded` 推进；commit 后进入 `committed`。
- `ClaimJob` 明确跳过 `created/uploading/uploaded`，未提交上传不会被 worker 提前执行。
- job 状态迁移同步 upload session；cancel 同步 session cancelled。
- admin retry 对 upload job 回到 validating，按 `upload_files.ingested_at` 续跑，不重复已提交事实。
- 发布时在 index builder 的同一只读事务内选择当前租户事件水位，避免并发写后使用过期 fact seq。
- tenant_id/upload_id 在写入前按单路径分量校验，阻止 artifact 逃出 upload root。
- 会话读模型保留创建时的 project/org/policy_id/policy_version/config_hash，不因 GET 时上下文为空而丢失归属。

### 2.3 qaqd 与 worker

- qaqd 负责 Bearer/Claims、tenant/project/org 写权限、policy 上传限制、manifest 校验和 HTTP 适配。
- worker 是 upload metadata 与 artifact 的唯一写者；qaqd 不直接写 SQLite。
- 文件字节数、SHA-256、相对路径、重复 file_id/path、总大小均在边界校验。
- artifact 写入唯一文件，metadata 提交后才对外可见；commit 前重新校验大小、SHA-256 与 manifest。
- worker 逐文件 normalize/ingest；全部文件成功并 snapshot active 后才 succeeded。
- 部分文件成功时发布已成功事实的 snapshot，job/session 进入 partial；admin retry 可续跑剩余文件。
- `GET /v1/uploads/{upload_id}` 与 `GET /v1/jobs/{job_id}` 支持超时、取消和排障恢复。
- 直接调用 `SubmitJob(upload_commit)` 被明确拒绝，避免内部调用方留下永不可 claim 的 created job。
- TTL 只限制 create/upload/commit；commit 后处理与 admin retry 不再因上传窗口过期而失败。

### 2.4 幂等与恢复

- create 使用冻结四元 job 幂等作用域；同键同请求返回原 session，同键不同 manifest 返回 409。
- commit 使用独立 commit key；同键同 manifest 可重放，同键不同 manifest 返回 409。
- 整文件重传同内容返回 verified 回执，不重复 artifact/fact。
- checksum 不匹配、未上传完成、过期会话、跨租户/跨 actor 访问均失败关闭。

## 3. 验证证据

以下命令均在 `qaq-arch/` 实际执行并通过：

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/check.sh race
bash scripts/check.sh audit
bash scripts/smoke.sh
```

结果：

- Protobuf lint/generate/SHA-256 对比：通过。
- `go build ./...`、`go vet ./...`：通过。
- `go test ./... -count=1`：通过。
- golden parity：通过。
- `go test -race ./... -count=1`：通过。
- `go mod tidy -diff`、`go mod verify`：通过。
- `qaqctl contract audit`：通过。
- `govulncheck ./...`：代码受影响漏洞为 0。
- 三进程 smoke：legacy ingest、search/fetch/resolve、async job、两段式上传、verify-chain、contract audit 全部通过。
- 新增测试覆盖：manifest 路径/格式/大小、重复创建、同键冲突、未提交不可 claim、checksum、重复上传、取消、跨租户/跨 actor、partial 发布、admin retry 续跑、并发写后 retry 发布、tenant 路径穿越、commit 后 TTL、直接 upload_commit 拒绝。

## 4. 独立审查

- 独立只读审查：P0 为 0；首轮发现 2 个 P1，均已修复并补回归测试。
- P1-1：并发写后上传 retry 使用过期 fact seq，导致已提交事实无法发布。修复为在 index builder 同一只读事务内选择当前租户事件水位。
- P1-2：tenant_id 可穿越 upload root。修复为 worker/store 入口与 artifact 写入前双重路径分量校验。
- 同时关闭：UploadSession 响应缺少 schema_version、上传读模型丢失 project/policy、直接 SubmitJob(upload_commit) 卡死、commit 后 TTL 误杀。
- 复验指出 `fact_seq=0` 语义重载风险；已改为独立 `BuildCurrentArtifact`，保留 `BuildArtifact` 的固定 seq 语义。
- 剩余非 P1 边界：失败重传孤儿 artifact 物理清理、ingesting 阶段取消策略、lease 续租/自动退避、大文件内存放大。

## 5. 明确边界

- M3-1 当前是**幂等整文件重传**，不支持 HTTP Range/分片断点续传。
- `structured` 上传格式尚未实现。
- transient 自动退避、dead letter、可配置 lease 尚未实现，仍属 M3-2。
- upload artifact 在 TTL 内允许 create/upload/commit；过期后拒绝新上传/提交，但物理清理任务尚未实现。
- 单文件 32MiB 上限来自 unary gRPC 边界；qaqd 会完整读入内存，worker 再接收一份字节。低内存容量结论必须由 M4 实测，不能从 smoke 推断。
- 真实证书三进程 mTLS smoke 按用户决定延后到 M4 或上线前。
- 本轮只完成 M3-1 核心切片；feedback/regression/rollback/entry edit、resolve 指纹、PolicySnapshot 跨契约统一、tenant expand/contract 尚未完成。

## 6. 下一步

1. 进入 M3-2：明确所有写 job 的 terminal/read-your-writes，补 transient 退避、dead letter、可配置 lease 与同 tenant 写顺序。
2. 实现 feedback/regression/rollback/entry_upsert/entry_edit 完整语义与 admin 审计。
3. 返回 M3-1 收口：按真实客户端需求决定 Range 断点续传优先级，并补 artifact 清理/保留策略。
4. M3-3/M3-4/M3-5 按路线推进，不提前做 M4/M5。

## 7. 产物索引

- 上传共享契约：`internal/upload/manifest.go`
- 上传存储：`internal/store/uploads_store.go`
- qaqd 上传适配：`internal/qaqd/uploads.go`
- worker 上传 RPC：`internal/worker/uploads.go`
- worker 上传处理链：`internal/worker/upload_process.go`
- 契约：`api/proto/qaq/worker/v1/worker.proto`、`api/openapi/openapi.json`、`api/schemas/upload.schema.json`
- 测试：`internal/upload/manifest_test.go`、`internal/store/uploads_store_test.go`、`internal/worker/uploads_test.go`、`internal/qaqd/uploads_test.go`
- 三进程证据：`scripts/smoke.sh`
- 恢复入口：`HANDOFF.md`
