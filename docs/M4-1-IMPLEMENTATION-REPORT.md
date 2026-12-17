# M4-1 实施报告：可观测性与运维端点

> generated_at：2026-12-06
> status：verified
> 范围：OTLP/HTTP trace 双写、W3C trace context、Prometheus 指标、admin/pprof、采样与告警样例。
> 不在本轮范围：M4-2 CLI/admin API、真实证书 mTLS smoke、M4-3 备份恢复、M4-4 容量压测、M4-5 发布门。

## 1. 目标与基线

- 在不改变业务响应、召回结果和 SQLite schema 的前提下，为 `qaqd/qaq-worker/qaq-index` 补齐可观测性。
- 基线：`master@2f453d1`；M3-5/M3-6 未提交改动继续保留。
- 默认 `/v1/retrieve` 必须继续通过既有 golden；本轮不 commit/push。

## 2. 已实现内容

### 2.1 Trace 双写与关联

- 保留 JSONL tracer 与记录形状，新增官方 OTel SDK + OTLP/HTTP exporter `v1.47.0`（升级至修复 GO-2026-6974 / GO-2026-6505 的版本）。
- 组合 tracer/span 让 JSONL 与 OTLP 共享同一 `trace_id/span_id`；`trace_id` 为 span-start 时冻结的权威值。
- 自定义 ID generator 复用合法 32-hex trace ID，支持 async job 在不新增数据库列的情况下恢复关联。
- 客户端 body `context.trace_id` 保留为 `client_trace_id`，不再覆盖权威 trace；响应增加标准 `traceparent` header。
- `BatchSpanProcessor` 异步导出；collector 故障只计数和日志，不影响业务，JSONL 仍是审计权威记录。
- qaqd 请求 span 在入口创建、出口结束，记录真实 `duration_ms`、HTTP status、policy/profile/job/snapshot 字段。
- HTTP/gRPC 提取与注入 W3C `traceparent`，保留既有 `X-Request-ID`、`X-Trace-ID` 与 gRPC 兼容 metadata。
- worker 输出 `job_stage` trace；index 输出 `index_search/fetch_evidence/fetch_document/admin_snapshot` trace。
- 敏感字段过滤同时覆盖 JSONL 与 OTLP；异常正文不导出。
- trace schema 与 emitter allowlist 对齐；代表性 qaqd/worker/index 记录通过真实 JSON Schema 校验。

### 2.2 指标

手写低基数 Prometheus registry，新增：

- HTTP/gRPC QPS 与延迟直方图；
- job stage 延迟；
- backlog/claimable；
- SQLite WAL 与 storage bytes；
- recall engine cache hit/miss；
- embedding prompt/total token；
- process CPU/RSS；
- OTLP export error。

标签仅允许固定 `service/operation/method/status_class/status_code/stage/component/kind`；request/trace ID、tenant/project、version/hash、query/token 不进入 label。

### 2.3 admin 与 pprof

- 三进程新增 `admin_listen`，缺省业务端口 +1000；M4-1 强制 loopback。
- admin 提供 `/healthz`、`/readyz`、`/metrics`。
- pprof 默认关闭，仅 `observability.pprof_enabled=true` 时注册 `/debug/pprof/*`。
- qaqd 业务端口原有 Bearer 保护的 `/metrics` 保留。

### 2.4 指标来源与采样

- backlog/claimable 复用 job claim 谓词，只读计数。
- WAL 来自 `<storage.path>-wal`；storage bytes 来自 SQLite/WAL/snapshot/upload 文件和目录。
- token 仅统计 OpenAI-compatible embedding 实际返回的 usage；不伪造 LLM 生成 token。
- cache 仅统计真实 `recallEngineForSnapshot` 缓存；不声称存在 embedding/query cache。
- 启动即采样；backlog/WAL/token 每 5 秒，目录存储每 30 秒；失败保留旧值并继续。

## 3. 关键文件

- `internal/observability/`：双写 tracer、metrics registry、admin、process/file metrics。
- `internal/transport/`：W3C propagation 与 gRPC metrics interceptor。
- `internal/qaqd/trace.go`：请求生命周期 span 与 HTTP 指标。
- `internal/worker/telemetry.go`：job stage trace/metrics。
- `internal/indexserver/telemetry.go`：index 方法 trace 与 cache metrics。
- `internal/store/jobs_store.go`：backlog/claimable 计数。
- `internal/embed/`：可选 token usage。
- `internal/metricssample/`：周期采样。
- `internal/config/`、`deploy/config.example.toml`：admin/pprof/OTel timeout。
- `api/schemas/trace.schema.json`、`internal/contractaudit/m4_observability.go`：契约门。
- `deploy/prometheus-alerts.yml`：初始告警样例，阈值待 M4-4 校准。
- `scripts/smoke.sh`：三进程 admin/metrics/pprof/trace 断言。

## 4. 验证证据

最终工作树实际执行并通过：

```text
gofmt / git diff --check
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/smoke.sh
bash scripts/migration-drill.sh
bash scripts/check.sh race
bash scripts/check.sh audit
python scripts/audit_static.py
go test ./... -count=1
go vet ./...
```

- `govulncheck ./...`：代码受影响漏洞 0；导入包 0；模块中仍有 2 个不被代码调用的漏洞。
- smoke：三进程 admin health/metrics、pprof 默认 404、ingest/search/fetch/resolve/job/upload/feedback/entry、trace 与 snapshot 审计全部通过。
- 默认 `/v1/retrieve` golden 逐字不变。
- trace schema：qaqd/worker/index 代表性记录通过真实 JSON Schema 校验；emitter allowlist 与 schema 51 个字段一致。
- 独立对抗审查：首轮 2 个 P1（trace 身份被 body 覆盖、schema 与 emitter 漂移）已修复并复验；最终 P0=0、P1=0。

## 6. 纠偏记录

- OTel `v1.44.0` 被 `govulncheck` 检出 GO-2026-6974 / GO-2026-6505；升级至 `v1.47.0` 后复扫为 0。
- OTLP 故障测试最初依赖 5 秒 batch 定时，race 下不稳定；改为显式 `ForceFlush`，故障路径可重复验证。
- 独立审查发现 body `context.trace_id` 在 span 启动后覆盖 JSONL 身份；改为权威 trace ID 冻结、client ID 隔离到 `client_trace_id`，并补 qaqd→worker 回归测试。
- trace schema 原与 emitter 长期存在 kind/field/required 漂移；本轮对齐 schema、allowlist，并增加可执行 schema 校验测试。

## 5. 已知边界

- admin metrics/pprof 仅 loopback；远程 scrape 与 admin 鉴权留待 M4-2。
- 真实证书三进程 mTLS smoke 未做。
- 存储指标是字节数，不是金额成本；当前没有 LLM 生成 token。
- 告警阈值是 M4-1 初值，不是硬化 SLO。
- worker 重启后，未持久化的 Knowledge Profile 三元组可能为空；这是 M3-6 已记录边界，本轮不新增 schema 列。
- HTTP 指标当前覆盖已鉴权的新式业务路由；401/403 与 legacy 路由的完整 QPS 留待 M4-2 统一 admin/HTTP 指标入口。
- JSONL 仍为同步文件写入；低配高并发下的吞吐边界留待 M4-4 实测，必要时再引入有界异步 writer。
- 当前没有流式端点；`traceResponseWriter` 的 `Flusher/Hijacker` 扩展能力在引入 SSE/WebSocket 时补齐。
- 三进程 OTLP 双写由 Go 集成测试覆盖；smoke 覆盖三进程 admin/metrics 与 JSONL，不启动独立 collector。
- 合法 32-hex `X-Trace-ID` / W3C `traceparent` 仍可作为分布式 trace 父上下文复用；调用方不得在无关请求间复用 trace ID。
- 非 32-hex 旧 `X-Trace-ID` 仅作为兼容响应头；权威 trace ID 以 `traceparent` 响应头与响应 body `context.trace_id` 为准。
- schema↔emitter 漂移由 Go 测试强制校验；`qaqctl contract audit` 负责 schema 结构门，二者共同组成契约防线。
- M4-2～M4-5 未完成，不能宣称生产就绪。
