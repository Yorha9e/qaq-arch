# 依赖审批与供应链基线

> generated_at：2026-12-06
> 状态：M4-5 内部演示门使用；新增/升级依赖仍需单独审批。

## 1. 审批规则

新增或升级直接依赖前，必须在 PR/评审记录中说明：

- 用途与替代方案；
- 上游仓库、版本、许可证；
- 维护状态与发布频率；
- 已知漏洞、传递依赖与运行时权限面；
- 对二进制体积、启动时间、内存和构建平台的影响；
- 回滚方式与兼容窗口；
- 审批人、日期与结论。

禁止在构建或运行时临时拉取未固定版本的工具/依赖。Go 模块版本以 `go.mod` / `go.sum` 为准，工具版本以 `scripts/tools.versions.env` 与 `.tools/tools.lock` 为准。

## 2. 当前直接依赖基线

以下为 2026-12-06 的存量直接依赖，纳入 M4-5 基线清单；不代表新增依赖无需审批。

| 模块 | 版本 | 许可证 | 用途 | 基线状态 |
|---|---|---|---|---|
| `github.com/jmoiron/sqlx` | `v1.4.0` | MIT | SQLite 访问辅助 | 存量基线 |
| `github.com/santhosh-tekuri/jsonschema/v6` | `v6.0.3` | Apache-2.0 | JSON Schema 校验 | 存量基线 |
| `go.opentelemetry.io/otel` | `v1.47.0` | Apache-2.0 | OTel API | 存量基线 |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp` | `v1.47.0` | Apache-2.0 | OTLP/HTTP trace exporter | 存量基线 |
| `go.opentelemetry.io/otel/sdk` | `v1.47.0` | Apache-2.0 | OTel SDK | 存量基线 |
| `go.opentelemetry.io/otel/trace` | `v1.47.0` | Apache-2.0 | Trace API | 存量基线 |
| `golang.org/x/sys` | `v0.49.0` | BSD-3-Clause | 平台系统调用 | 存量基线 |
| `google.golang.org/grpc` | `v1.83.2` | Apache-2.0 | 进程间 gRPC | 存量基线 |
| `google.golang.org/protobuf` | `v1.36.12` | BSD-3-Clause | Protobuf 契约运行时 | 存量基线 |
| `modernc.org/sqlite` | `v1.64.0` | BSD-3-Clause | 纯 Go SQLite 驱动 | 存量基线 |

许可证核对来源为各上游仓库的 license API；版本以 `go.mod` 为准。间接依赖随 `go.sum` 固定，并通过 `go mod verify` 与 `govulncheck` 审计。

## 3. 门禁与证据

统一演示门会生成：

- `var/release-gate-report.json`：命令、退出码、耗时、Git/Go/包信息；
- `var/release-evidence/go-modules.json`：`go list -m -json all` 输出；
- `var/release-evidence/tools.versions.env` 与 `tools.lock`；
- `var/release-evidence/audit.log`：`go mod tidy -diff`、`go mod verify`、contract audit、`govulncheck` 输出；
- 交付包 `MANIFEST.json`：源提交、source tree、dirty 状态、构建参数与文件 SHA-256；该校验是清单/内容自洽性检查，不是密码学签名。

核心命令：

```bash
python scripts/release_gate.py --version dev
python delivery/scripts/package.py --verify dist/qaq-delivery-dev-<timestamp>
```

`govulncheck` 不是完整供应链审计；仍需评审依赖来源、CI action pin、工具二进制与构建日志。
