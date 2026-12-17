# M1 实施报告：契约与三进程垂直切片

> generated_at: 2026-12-05
> status: `vertical_slice_verified / m1_exit_pending_mtls_smoke`
> 范围：`qaq-arch/` 独立施工目录；未修改 `qaq-agent/` 生产代码、配置或历史结果。
> Git：`master` 分支，尚无提交；本报告不代表已发布。

## 1. 目标

把已批准的架构与接口冻结转成可编译、可运行、可审计的最小闭环：

```text
qaqd → qaq-worker → SQLite/WAL + jobs/outbox
qaqd → qaq-index → immutable snapshot → EvidenceBundle
```

本轮不以完整召回 parity、生产容量或上传大文件闭环为退出条件。

## 2. 已完成

### 2.1 契约与生成

- `api/proto/qaq/common/v1/common.proto`
- `api/proto/qaq/index/v1/index.proto`
- `api/proto/qaq/worker/v1/worker.proto`
- `api/gen/go/` 已由 `buf generate` 生成，禁止手改。
- 13 份 JSON Schema 与 OpenAPI 3.1 已落盘。
- 4 个 P0 correctness 已并入：
  - 幂等作用域 `(tenant_id, actor_or_service_identity, job_type, idempotency_key)`，支持 lookup；
  - `search_inline_text_max_chars=0` 默认不截断；
  - 旧同步适配映射 409/403/400/503/504，504 带 `job_id`；
  - `insecure_dev` 显式告警与确认，生产强制 mTLS。

### 2.2 Go 与共享包

- Module：`github.com/Yorha9e/qaq-arch`，Go `1.26.12`。
- `internal/apierr`：统一错误信封、HTTP/gRPC/legacy 映射。
- `internal/identity`：静态 Bearer/Claims 与旧授权谓词。
- `internal/policy`：版本化 TOML profile、default→tenant→project、原子 Reload、PolicySnapshot。
- `internal/config`：严格 TOML 解析与部署安全校验。
- `internal/observability`：OTel trace API、JSONL trace、Prometheus 文本 `/metrics`、health/ready。
- `internal/transport`：mTLS/local_cert/insecure_dev、service identity、HTTP/gRPC 中间件。
- `internal/plugin`：Plugin Core、manifest/capability handshake、四个业务工具定义。

### 2.3 存储与任务

- SQLite/WAL；worker 单写，qaqd `mode=ro&query_only=ON`。
- `jobs/outbox/events/snapshot_manifests/entries/chunks/vectors/projects/relations` schema。
- job 四元幂等作用域、lookup、lease claim、状态机、结构化 result 持久化。
- per-tenant 事件链：`SHA256(payload || 0x1f || prev_hash)`。
- 固定 `fact_seq` 的索引 artifact 构建、checksum、原子激活与旧 active 保留。

### 2.4 三进程与运维

- `qaqd`：search/fetch/resolve、async job create/get/lookup/cancel、legacy ingest/retrieve。
- `qaq-worker`：WorkerCommand、ingest/feedback 执行、snapshot 构建与激活、admin retry/rebuild/rollback。
- `qaq-index`：IndexService、raw candidates + representatives、fetch、snapshot 激活与权限/路径/checksum 校验。
- `qaqctl`：config validate、contract audit、doctor、job get、verify-chain、snapshot status/rollback。
- 单机 dev 配置：`deploy/config.example.toml`，端口 `18080/18081/18082`，健康端口 `+1000`。

## 3. 验证证据

以下命令均在 `qaq-arch/` 实际执行并通过：

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/check.sh race
bash scripts/check.sh audit
bash scripts/smoke.sh
```

结果：

- `buf lint + generate + SHA-256 对比`：通过。
- `go build ./...`、`go vet ./...`：通过。
- `go test ./... -count=1`：通过。
- `go test -race ./... -count=1`：通过。
- `go mod tidy -diff`、`go mod verify`：通过。
- `qaqctl contract audit`：通过。
- `govulncheck ./...`：`No vulnerabilities found`（代码受影响漏洞为 0）。
- 三进程 smoke：ingest → search → fetch → resolve → async job → job succeeded → verify-chain → contract audit，全部通过。

供应链修复记录：

- Go `1.26.5` → `1.26.12`，修复标准库已知漏洞。
- `golang.org/x/net v0.55.0` → `v0.60.0`。
- `google.golang.org/grpc v1.81.1` → `v1.83.2`。

## 3.1 独立代码审查与修复

只读 code review 首轮发现 1 个 P0、6 个 P1；均已修复并补回归测试：

- P0：`/v1/fetch/document` 未传 project 时可跨项目读取；现由 index 与 qaqd 双层校验 project/scope。
- P1：幂等哈希误含 request/trace/policy runtime 字段；现同键重试稳定重放。
- P1：多项目/org-only 身份 search 因可见性未下发而 503；现下发完整允许 scope 集合。
- P1：索引全局 active 指针导致租户互相踢下线；现按 tenant 维护 active snapshot。
- P1：重复 Markdown ingest 撞唯一键并返回 503；现幂等成功。
- P1：gRPC 默认 4MiB 限制；现收发上限 32MiB。
- P1：expected version/seq 未实际比较；现持久化并在执行前返回 `version_conflict`。

独立复验结论：P0/P1 清单为空，未发现修复引入的新 P0/P1。回归测试位于：

- `internal/qaqd/isolation_test.go`
- `internal/index/index_test.go`
- `internal/indexserver/server_test.go`
- `internal/store/jobs_store_test.go`
- `internal/ingest/service_test.go`
- `internal/worker/service_test.go`
- `internal/transport/grpc_test.go`

## 4. 已知边界（不得表述为已完成）

- 五路召回中的 entity/title/time 仍是简化实现；尚未与 `qaq-agent` golden corpus 做逐字/逐序 parity。
- 两段式 uploads、feedback regression/rollback、entry upsert/edit 的完整业务语义尚未实现；对应 job type 当前失败关闭。
- transient 退避重试、dead letter、可配置 lease 尚未完整；当前 claim lease 固定 5 分钟。
- OTel trace API 与 JSONL 已接入；OTLP exporter 尚未接线，完整 OTel + Prometheus 指标语义留到 M4。
- qaq-index 的 active snapshot 当前在内存中；重启后需要重新激活 manifest。
- mTLS 配置、证书加载与 identity 提取有单测，但尚未执行真实证书的三进程互联 smoke。
- 尚未进行 2 vCPU/4GB 容量压测，不承诺 QPS、p95/p99 或生产 SLA。
- 尚未实现 SSO、文档 ACL、字段脱敏、ABAC、Postgres、ANN、Kafka、Kubernetes 或外部向量库。

## 5. 下一步

1. 补真实本地证书的三进程 mTLS smoke，关闭 M1 最后一个退出项。
2. 进入 M2：固定 internal golden corpus，完成五路召回、RRF、资格门、折叠、anchor/conflict 的逐字/逐序 parity。
3. 进入 M3：两段式上传、feedback/regression/rollback/entry edit、租户迁移与回滚演练。
4. 进入 M4：OTLP 导出、完整指标/告警、备份恢复、故障演练与容量报告。

## 6. 产物索引

- 契约基线：`docs/CONTRACT-BASELINE.md`
- Go 包接口：`docs/GO-INTERFACES.md`
- 架构图：`docs/ARCHITECTURE.md`
- 工作流：`docs/WORKFLOW.md`
- 审计矩阵：`docs/AUDIT.md`
- 实施计划：`docs/IMPLEMENTATION-PLAN.md`
- 恢复入口：`HANDOFF.md`
