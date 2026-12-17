# QAQ Arch 施工工作流

> status: `construction_workflow`
> 适用范围：`qaq-arch/` 的契约、实现、审计、shadow/canary 与回滚
> 硬约束：先契约后实现；正确性、权限、故障与回滚是硬门；性能只记录与告警。
> 当前状态：`[fact]` M1 垂直切片与 M2 parity 已落地；`generate-check/check/test/parity/race/audit/smoke` 全部通过。

## 1. 角色与不可变边界

| 角色 | 职责 |
|---|---|
| Contract owner | 维护 `docs/CONTRACT-BASELINE.md` 与审批状态；契约变更先评审，不直接改实现迁就契约 |
| Builder | 按 `docs/IMPLEMENTATION-PLAN.md` 实现垂直切片，补充契约测试、权限测试与故障测试 |
| Reviewer | 检查契约一致性、信任边界、事件链/snapshot 不变量、回滚路径与供应链 pin |
| Release operator | 执行 shadow/canary、审计矩阵、备份与回滚演练，归档证据 |

施工期间保持以下边界不变：

- 不改 `../qaq-agent/` 的生产默认配置、prompt、credit、动作层或历史 results。
- 不重跑历史 benchmark，不把最小闭环当作性能基线。
- 不引入 Postgres、Kafka、Kubernetes、外部向量库或配置中心作为首版前置条件。
- 新依赖、新存储、新协议必须先审批；工具版本集中在 `scripts/tools.versions.env`。
- 不自动提交 Git；提交与发布由外层流程明确触发。

## 2. Contract-first

### 2.1 顺序

1. **读基线**：`docs/CONTRACT-BASELINE.md` → `HANDOFF.md` → `README.md` → 上游接口冻结文档。
2. **写契约**：先落 `api/proto/`、`api/openapi/`、`api/schemas/`，再写实现。
3. **并入 4 个 P0**：
   - 幂等键作用域 `(tenant_id, actor_or_service_identity, job_type, idempotency_key)`，支持按 key 找回 job；
   - `search_inline_text_max_chars = 0` 默认不截断；
   - 旧同步适配映射 `409/403/400/503/504`，504 带 `job_id`；
   - mTLS 提供显式 `insecure_dev`/本地证书模式，生产强制 mTLS。
4. **契约测试**：Protobuf/OpenAPI/JSON Schema 解析、必填字段、枚举、错误信封、状态机、跨语言 golden fixture。
5. **生成**：由契约生成代码，禁止手改生成文件；`make generate-check` 验证生成物与契约一致。
6. **实现**：只允许在契约覆盖的边界内写代码；契约缺口先回契约层。
7. **验收**：build/vet/test/race → 权限/故障/事件链/snapshot/供应链审计 → shadow/canary。

### 2.2 契约变更门

- 破坏性变更必须显式版本化；`/v1` 与 `schema_version` 不允许静默改语义。
- 新增字段必须向后兼容；删除/改枚举/改错误映射需要迁移期与回滚方案。
- 契约评审结论写回文档与审计证据；未批准不得进入 canary。
- `qualified` 过滤、job 终态、旧 config 兼容等 P1 澄清在对应 M 里程碑关闭，不阻塞已冻结 P0。

## 3. 本地工具与生成

### 3.1 工具安装

```bash
make bootstrap
# 等价于
make tools
```

- 工具二进制安装到 `qaq-arch/.tools/bin/`，module cache、build cache、临时目录也限制在 `.tools/`。
- 不执行全局 `go install`，不写全局 `GOPATH/bin`。
- Go 版本固定为 `1.26.11`；脚本使用 `GOTOOLCHAIN=auto`，允许 Go 按 `go.mod` 选择已固定的补丁版本。
- 当前 pin：`buf`、`protoc-gen-go`、`protoc-gen-go-grpc`、`govulncheck`。来源：`scripts/tools.versions.env`。

Windows PowerShell 直接执行：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\bootstrap-tools.ps1
```

### 3.2 生成与生成物校验

```bash
make generate        # 按仓库根目录的 buf 配置生成
make generate-check  # lint + generate + 比较生成前后 SHA-256，不要求干净工作树
```

规则：

- 根目录 `buf.yaml` 与 `buf.gen.yaml` 是当前生成入口；也兼容 `api/proto/` 内的配置。没有 `.proto` 时仅允许脚手架阶段跳过。
- 一旦存在 `.proto`，缺少 buf 配置、工具未安装、lint 失败或生成后产生差异都失败。
- `generate-check` 比较生成前后的文件哈希，因此可在未提交工作树中运行；生成物仍必须与契约一起评审。
- 生成目录不得加入 `.gitignore`；生成物必须与契约一起评审。

Windows PowerShell：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\generate.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\generate.ps1 -Check
```

## 4. Build / Vet / Test / Race

| 门 | 命令 | 内容 | 失败策略 |
|---|---|---|---|
| Format/Static/Build | `make check` | `gofmt -l`、`go build ./...`、`go vet ./...`，`-mod=readonly` | 有未格式化文件、构建或 vet 错误即失败 |
| Unit/Contract | `make test` | `go test ./... -count=1` | 不允许 flaky 重试掩盖失败 |
| Parity | `make parity` | 旧链路 golden 与 qaq-arch raw pool/qualified representatives 对拍 | 顺序、字段、正文或治理元数据漂移即失败 |
| Race | `make race` | `go test -race ./... -count=1` | 数据竞争即失败 |
| Audit | `make audit` | 静态契约/配置审计、`go mod tidy -diff`、`go mod verify`、`qaqctl contract audit`、`govulncheck ./...` | 配置漂移、模块差异或已知漏洞即失败 |
| Smoke | `make smoke` | 三进程真实 ingest → search → fetch → resolve → async job → upload → legacy feedback → entry upsert → 发布后检索 → verify-chain | 任一断言失败即失败 |
| Migration drill | `make migration-drill` | 合成旧库 expand → backfill → verify → switch → rollback → contract-plan，校验源库只读与事件链 | 任一断言失败即失败 |
| Full gate | `make generate-check check test parity smoke migration-drill race audit` | 按顺序执行全部硬门 | 任一失败停止发布 |

Windows PowerShell：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check.ps1 -Mode check
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check.ps1 -Mode test
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check.ps1 -Mode race
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check.ps1 -Mode audit
```

当前门禁说明：

- `make tools` 安装固定版本工具到 `.tools/`。
- `make generate-check` 在缺少 `.proto`、buf 配置或工具时失败关闭。
- `make check/test/race/audit/smoke` 在缺少 `go.mod` 时失败关闭，不会把“没有代码”报告成通过。
- 仅文档/配置变更可先运行 `python scripts/audit_static.py` 验证工作流资产与 TOML/profile 一致性。

## 5. Shadow

目标：在不影响旧链路的前提下证明新读路径行为等价。

1. 固定 internal tenant 的 golden corpus、query 集、policy 与 index/fact 版本。
2. 旧 `qaq-agent` 与新 `qaqd → qaq-index` 并行执行只读查询；新链路不写事实、不触发反馈。
3. 对比 raw candidate 顺序、representatives 顺序、`pool_size/folded`、治理元数据、CitationEnvelope、SourceRef 与错误信封。
4. 对 `search_inline_text_max_chars=0` 的默认 profile，正文必须逐字一致；显式截断 profile 单独验证 `text_truncated/text_sha256/fetch_handle`。
5. 记录差异报告；任何 correctness 差异阻断 canary。性能数据单独记录，不用于掩盖行为差异。

退出条件：

- internal 历史 entry/chunk ID、SourceRef、事件 seq/hash 不重算；
- 权限负例全部失败关闭；
- index/embedding 故障不返回空结果或旧快照；
- 差异为 0，或差异已有明确审批与迁移说明。

## 6. Canary

按 `tenant → project → traffic`  expand，不按进程局部开关。

1. **expand**：部署兼容 schema 与新进程，旧路径保持可读；feature flag 默认关闭。
2. **read canary**：先对 internal 的少量项目开放 search/fetch/resolve，保留旧路径开关。
3. **write canary**：开放 upload/ingest/feedback job；验证幂等、expected version/seq、504 找回 job、read-your-writes。
4. **观察**：job backlog、dead letter、lease 回收、WAL、snapshot 发布失败、错误码分布、trace 与审计链。
5. **扩大**：只有 correctness、权限、故障、事件链、snapshot、供应链审计全绿后才扩大 tenant/project 范围。
6. **contract**：旧同步适配保留一个发布周期；确认无兼容依赖后移除旧路径。

停止条件（任一触发即回滚或暂停扩大）：

- 越权、跨租户泄露、Plugin 获得 admin scope；
- index/worker/embedding 故障被包装成成功、空结果或 202；
- 同键不同请求未返回 409，或 504 后无法找回 job；
- 事件链断裂、snapshot checksum 不匹配、旧 active snapshot 被覆盖；
- 旧二进制无法在兼容 schema 阶段读取；
- 出现 critical/high 安全漏洞或未审批依赖。

## 7. 回滚

### 7.1 回滚层级

| 层级 | 动作 | 边界 |
|---|---|---|
| 路由/feature flag | 关闭新 API/Plugin/worker/index 路由，切回旧路径 | 仅限 expand 后兼容 schema；不删事实 |
| snapshot | 将 active pointer 切回旧 manifest | 不删除已提交事实；新租户数据隔离保留 |
| 应用版本 | 回退到兼容的上一版本二进制/配置 | 旧二进制不承诺读取新 schema 或处理新 jobs/outbox |
| schema | 仅在 contract 阶段且无兼容依赖后执行 | 不在 canary 期间做破坏性回滚 |

### 7.2 回滚前检查

- schema 处于 expand/dual-read 兼容阶段；
- 旧路径可读，旧二进制写入限制已明确；
- 按 tenant `verify-chain` 通过；
- 目标 snapshot manifest/checksum 可加载，旧 active pointer 可用；
- 备份与恢复步骤已验证，job/outbox 无未解释积压。

### 7.3 回滚步骤

1. 暂停新流量与写 canary，记录当前 `config_hash/policy_version/index_version/fact_seq`。
2. 关闭新路由 feature flag；保留已入队 job，不直接删库。
3. 必要时执行 snapshot rollback，将 active pointer 指向旧 manifest。
4. 恢复兼容应用版本与配置；确认 `/healthz`、`/readyz`、search/fetch/resolve 与旧同步错误映射。
5. 按 tenant 验证事件链、snapshot checksum、job 终态与 read-your-writes。
6. 归档回滚报告：触发条件、影响租户、步骤、证据、未解决项。

### 7.4 回滚后验证

```bash
make generate-check
make check
make test
make race
make audit
make smoke
make migration-drill
```

不得用删除事实、重算 internal 历史 hash 或强制覆盖 active snapshot 的方式“完成”回滚。

## 8. Windows 友好说明

- 推荐安装 Go `1.26.11`、Git for Windows、GNU Make；PowerShell 5.1 可直接运行 `scripts/*.ps1`。
- 没有 Make 时，使用 `scripts/check.ps1`、`scripts/generate.ps1`、`scripts/bootstrap-tools.ps1`、`scripts/run.ps1`。
- Bash 用户使用对应 `.sh`；两种入口执行同一套 Go 命令与版本约束。
- `.tools/`、`bin/`、`out/`、`var/` 已被 `.gitignore` 忽略；不要提交本机证书、数据库、快照或日志。
- `insecure_dev` 仅允许 `deployment.environment = "dev"` 且监听 loopback；生产配置必须 `mtls`。

## 9. 证据归档

每次里程碑至少归档：

- 契约 diff 与评审结论；
- `generate-check/check/test/race/audit` 命令与退出码；
- 权限、故障、事件链、snapshot、回滚报告；
- shadow 差异报告与 canary 观察窗口；
- 工具版本、`go mod verify`、`govulncheck` 结果；
- 未决项与下一次验证动作。

证据路径使用项目相对路径；不记录原始 query、token、证书私钥或生产凭据。
