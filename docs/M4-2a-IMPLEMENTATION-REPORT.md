# M4-2a 实施报告：运维入口与真实 mTLS 互联

> generated_at：2026-12-06
> status：verified
> 范围：qaqctl Knowledge Profile / job retry、qaqd admin HTTP、qaq-ops 审计、doctor 加固、真实本地证书三进程 mTLS smoke。
> 不在本轮范围：完整 config 文档 API、admin snapshot HTTP API、生产证书轮换、M4-3～M4-5。

## 1. 目标与基线

- 在不破坏 worker 单写、qaqd 只读和业务租户隔离的前提下，补齐第一个可验证的运维切片。
- 基线：`master@2f453d1`；M3-5/M3-6/M4-1 改动仍在工作树，未提交、未 push。
- 默认 `/v1/retrieve` 继续通过 golden；业务响应不变。

## 2. 已实现内容

### 2.1 Worker 运维契约

- 新增 `RecordOpsAudit` RPC，只允许 `qaqd` 服务身份调用，只接受 `knowledge_profile.*` 事件。
- 审计写入 `qaq-ops` 链，不创建 job/outbox，不写业务租户。
- 审计详情自动记录 authenticated `service_identity`，覆盖调用方伪造值。
- 新增 `AdminGetJob` RPC：允许 `qaqd/qaq-admin/qaqctl`，同租户跨 actor 读取；业务 `GetJob` 仍保持 actor 隔离。
- `RetryJob` 允许 `qaqd/qaq-admin/qaqctl`，同租户跨 actor 重试；requested/applied/failed 审计由 worker 统一写入。

### 2.2 qaqd admin HTTP

监听在现有 loopback admin 端口，保留 health/metrics/pprof，并新增：

- `GET /v1/admin/knowledge-profile`
- `POST /v1/admin/knowledge-profile/validate`
- `GET /v1/admin/knowledge-profile/status`
- `POST /v1/admin/knowledge-profile/reload`
- `GET /v1/admin/jobs/{job_id}`
- `POST /v1/admin/jobs/{job_id}/retry`

所有路由要求 Bearer 鉴权；读取要求 `admin:read`，变更要求 `admin:write`。Knowledge Profile 选择默认绑定 token 所属 tenant，project 按 claims 可见性校验；`AllAccess` 可显式跨租户。

Profile reload 在 `profileReload` 锁内完成 hash 校验与 Provider reload；requested 审计失败则不 reload，applied 审计失败明确返回 `reload_applied=true`。审计包含 tenant/project/profile 与 old/new policy/profile 身份。

### 2.3 qaqctl

新增：

```text
qaqctl knowledge-profile validate [--file PATH]
qaqctl knowledge-profile list
qaqctl knowledge-profile status [--tenant ID] [--project ID] [--profile ID]
qaqctl knowledge-profile reload [--tenant ID] [--project ID] [--profile ID] [--expected-config-hash HASH]
qaqctl job retry --job-id ID --tenant ID [--reason TEXT] [--actor NAME]
```

- `--admin-token` 默认读取 `QAQ_ADMIN_TOKEN`；非 loopback admin URL 强制 HTTPS。
- token 不进入日志、trace、metrics 或审计详情。
- `job retry` 非 insecure_dev 必须提供 `qaqctl` 客户端证书。

### 2.4 doctor

新增检查：

- Knowledge Profile 目录加载；
- local_cert/mtls CA 与服务证书有效期、链信任、EKU；
- `qaq-ops` 事件链完整性。

### 2.5 真实 mTLS smoke

新增 `scripts/smoke-mtls.sh`：

- 临时生成 CA 与 `qaqd/qaq-worker/qaq-index/qaqctl` 证书；
- 三进程真实 TLS 互联；
- HTTP ingest/search、async job、admin job read/retry 授权；
- Knowledge Profile status/reload、CLI status/reload、`qaq-ops` chain 校验；
- qaqctl doctor、snapshot status/rollback；
- admin 401/403 负例；
- qaqd 证书不能通过 CLI admin 身份预检。

## 3. 关键文件

- `api/proto/qaq/worker/v1/worker.proto`、`api/gen/go/qaq/worker/v1/`
- `internal/worker/ops_audit.go`、`internal/worker/admin.go`、`internal/worker/service.go`
- `internal/qaqd/admin.go`、`internal/qaqd/profile_reload.go`
- `internal/kprofile/provider.go`
- `internal/observability/admin.go`
- `cmd/qaqctl/admin_http.go`、`cmd/qaqctl/knowledge_profile.go`、`cmd/qaqctl/job_retry.go`、`cmd/qaqctl/commands.go`
- `api/openapi/openapi.json`、`internal/contractaudit/m4_admin.go`
- `scripts/smoke-mtls.sh`、`.github/workflows/ci.yml`、`Makefile`

## 4. 验证证据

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
- mTLS smoke：真实三进程互联、admin job read/retry、Profile reload、CLI status/reload、qaq-ops 链内容与完整性、doctor、snapshot rollback、admin 401/403 全部通过。
- 独立审查：首轮 1 个 P0、5 个 P1 已修复并复验；最终 P0=0、P1=0。

## 5. 纠偏记录

- 独立审查首轮发现 qaqd→worker admin RPC 被旧身份门拒绝（P0）；新增 admin-only RPC 授权，不放宽业务 GetJob/CancelJob。
- 审查发现 CLI job retry 绕过 qaq-ops 审计（P1）；审计下沉到 worker，HTTP 与 CLI 共用。
- 审查发现 OpenAPI retry body 与 handler 不一致（P1）；补齐 `job_id` 并校验 path/body 一致。
- 审查发现 RecordOpsAudit 可伪造 config 事件（P1）；移除 config 前缀，并收紧为 qaqd + knowledge_profile 专属。
- 审查发现 mTLS negative 只是 CLI 预检（P1）；补充真实 admin HTTP、worker 授权与 qaq-ops 链端到端覆盖，并修正文案。
- 审查发现 reload hash 校验与 reload 之间存在 TOCTOU；改为同一把 `profileReload` 锁内完成。
- 审查发现 admin Profile 可跨租户；改为默认绑定 token tenant，project 按 claims 可见性校验。

## 6. 已知边界

- 完整 `/v1/admin/config` 文档 API 与 admin snapshot HTTP API 留待 M4-2b。
- SIGHUP reload 仍为 host-trust 路径，只写 JSONL/OTel trace，不写 qaq-ops；admin HTTP reload 已写 qaq-ops。
- CLI `knowledge-profile list` 读取本地磁盘；admin GET list 读取运行中 Provider，两者在磁盘已改但未 reload 时会不同。
- `knowledge-profile validate --file` 返回 base profile hash；reload 需要 overlay 后的 hash。
- CLI reload 未提供 hash 时会先读取当前 hash；需要严格乐观并发时应显式传 `--expected-config-hash`。
- Profile reload 锁覆盖 worker 审计 RPC；worker 慢时会阻塞并发 reload/SIGHUP。
- 事件链 hash 仍未覆盖 `events.actor/wall_ts` 列，这是既有审计边界。
- 生产证书签发、轮换、吊销与秘密管理未实现；本轮只证明真实本地 mTLS。
- M4-3～M4-5 未完成，不能宣称生产就绪。
