# qaq-query 0.2.0

MCP stdio 查询插件，工具名默认是 `query`，可通过 `QAQ_TOOL_NAME` 配置为 `query_arch` 等合法名称。服务器描述明确为：

> dual-mode: qaq-arch native /v1/search + legacy /v1/retrieve

插件优先调用 qaq-arch 原生检索接口；只有在 `auto` 模式且原生接口返回 HTTP `404` 或 `405` 时，才回退到 legacy `/v1/retrieve`。`401`、`403`、`400`、`500` 等错误会直接暴露，不会静默切换协议。

## 契约边界

- `qaq-arch/internal/plugin` 是 qaq-arch 的**插件契约层**，负责 manifest、capability、scope 和 handshake 的 transport-neutral 定义。
- 本目录中的 `server.mjs` 是 **MCP stdio 适配器**：它实现 MCP/JSON-RPC，并通过 HTTP 调用 qaq 检索 API。
- 本插件**不实现 Plugin Host**，也不宣称 qaq-arch 的 Plugin Host 已经实现。`kimi.plugin.json` 是 MCP 客户端启动清单，不是 `internal/plugin` 的 Go manifest。

## 文件

- `server.mjs`：双模式 MCP stdio 服务及可导出的纯函数。
- `kimi.plugin.json`：0.2.0 启动清单，默认指向 `http://127.0.0.1:18080`。
- `server.test.mjs`：基于 `node:test` 和本地 HTTP mock 的测试，无第三方依赖。
- `COMPATIBILITY.md`：新架构、新架构 legacy 兼容层和旧架构的差异说明。

## 配置

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `QAQ_BASE_URL` | `http://127.0.0.1:18080` | qaq HTTP 服务地址，可带基础路径 |
| `QAQ_TOKEN` | `dev-token` | Bearer token |
| `QAQ_API_MODE` | `auto` | `auto`、`v1` 或 `legacy` |
| `QAQ_TOOL_NAME` | `query` | MCP 工具名，必须匹配 `^[a-z][a-z0-9_]*$` |
| `QAQ_TENANT_ID` | `internal` | 原生检索默认 tenant |
| `QAQ_POLICY_ID` | `default` | 原生检索默认 policy |
| `QAQ_KNOWLEDGE_PROFILE_ID` | 未设置 | 可选的 knowledge profile |
| `QAQ_TIMEOUT_MS` | `120000` | 单次 HTTP 请求超时，必须是正整数 |

工具参数 `tenant_id`、`policy_id`、`knowledge_profile_id` 优先于对应环境变量。`project_id` 没有环境变量默认值。

> **安全警告**：默认 `dev-token` 必须与部署端 `QAQ_TOKENS_JSON` 中配置的 token 完全一致，否则请求会返回 `401`。生产部署必须覆盖默认 token，并使用部署实际颁发的凭据。

> 旧架构用户必须覆盖 `QAQ_BASE_URL`。本版本默认 `18080` 面向 qaq-arch；旧版 qaq-agent 示例曾使用 `8096`，不会自动探测或继承该地址。

## 全局并存：旧版 query 与新版 query_arch

需要同时保留旧架构和新架构时，让两个 MCP 实例使用不同的工具名：

| 实例 | 推荐工具名 | 推荐后端配置 |
| --- | --- | --- |
| 旧版 qaq-agent 插件 | `query`（保持默认） | `QAQ_BASE_URL` 指向旧服务，例如 `http://127.0.0.1:8096`；使用 `legacy` 检索 |
| 本插件新架构实例 | `query_arch` | `QAQ_BASE_URL=http://127.0.0.1:18080`，`QAQ_API_MODE=v1` 或 `auto` |

新版实例至少设置：

```text
QAQ_TOOL_NAME=query_arch
QAQ_BASE_URL=http://127.0.0.1:18080
QAQ_API_MODE=v1
```

`tools/list` 只公布配置的工具名，`tools/call` 只接受该名称，输出中的 `tool` 也返回实际配置名。若 MCP 客户端要求全局 `mcpServers` 实例 ID 唯一，还应给两个实例使用不同的服务器 ID；工具名本身也必须避免冲突。

## 工具输入

当前配置的工具名（默认 `query`）接受以下参数：

- `query`：必填，非空字符串，最多 8192 个字符；发送前会去除首尾空白。
- `project_id`：可选项目过滤器。
- `k`：整数，默认 `20`，兼容旧插件行为限制在 `1..50`；越界值会被收口到边界。
- `raw`：布尔值，默认 `false`。
- `tenant_id`、`policy_id`、`knowledge_profile_id`：可选原生上下文覆盖值。

未知参数、错误类型、空 `query` 会在发出 HTTP 请求前被拒绝。

## 请求模式

### `v1`

发送 `POST /v1/search`：

```json
{
  "schema_version": "1",
  "context": {
    "tenant_id": "internal",
    "project_id": "",
    "policy_id": "default"
  },
  "query_text": "example",
  "k": 20,
  "include_raw_candidates": false
}
```

未提供 `project_id` 时，原生 context 中的 `project_id` 为空字符串，因为原生请求 context 需要该字段。提供 knowledge profile 时，context 会增加 `knowledge_profile_id`。

### `legacy`

发送 `POST /v1/retrieve`：

```json
{
  "query": "example",
  "filter": {},
  "k": 20
}
```

仅当提供 `project_id` 时，`filter` 才包含 `{ "project_id": "..." }`。legacy 请求不发送 tenant、policy 或 knowledge profile 字段。

### `auto`

1. 先调用 `/v1/search`。
2. 如果返回 `404` 或 `405`，使用相同查询参数调用 `/v1/retrieve`。
3. 其他 HTTP 状态、网络错误或原生成功响应中的无效 JSON 都不会触发回退。

输出中的 `api_mode` 和 `endpoint` 报告**实际成功使用**的模式与路径，因此 `auto` 回退后显示 `legacy` 和 `/v1/retrieve`。

## 输出

每次调用返回统一外层结构：

```text
api_mode
endpoint
tool
request
http_status
raw_response_bytes
response
```

`raw_response_bytes` 是后端 HTTP 响应体的实际 UTF-8 字节数，包含后端 JSON 中的空白。

默认 `response` 是紧凑证据视图，至少包含：

```text
hits
total_hits
returned_hits
excerpt_strategy
pool_size
folded
```

原生模式额外保留：

```text
context
index_version
policy_version
request_id
trace_id
citations
snapshot_fact_seq
```

`response.context` 保留后端返回的权威 `tenant_id`、`project_id`、`policy_id`、`knowledge_profile_id` 和 `config_hash`。原生 `request` 的这些标量字段及 `request.context` 也优先使用后端 `evidence_bundle` / `context` 回填，而不是只回显调用参数。

legacy 或 `auto` 回退到 legacy 时，`request.tenant_id`、`policy_id`、`knowledge_profile_id` 为 `null`，`scope_applied=false`，`scope_source=token_claims`。这是因为 legacy 作用域来自 token claims，插件不能把原生 context 参数伪装成已应用的 legacy 作用域。

原生 `hits` 从 `representatives` 映射，除原有检索字段外，还保留以下治理字段：

```text
tenant_id
canonical_id
alias
conflict
conflict_with
date
folded_into
document_id
current_document_version
supersedes_id
rank
text_sha256
fetch_handle
```

legacy `hits` 保持旧字段，并补充 `tenant_id`、`auth`、`conflict_with`、`alias`、`canonical_id`、`date`。这些字段只在后端提供时保留；缺失标量为 `null`，缺失列表为 `[]`，不会伪造。`evidence_id` 同样只在后端提供时补充。

### 摘录策略

- 默认只返回前 6 个 hit。
- 每个 hit 从原文中取最多 1200 个字符的查询词窗口。
- 全文不足 1200 字符时策略为 `full`。
- 连续 CJK 序列会生成重叠 2-gram，中文查询可进入查询词窗口而不是恒走头部。
- 没有可识别查询词时使用头部窗口，策略为 `head`。
- 命中查询词时使用 `query_term_window`，并输出 `excerpt_start`、`excerpt_end`。
- `text_chars` 是摘录前的原文字符数；`text_truncated` 同时反映后端截断和插件摘录截断。
- 窗口外的 `[…before…]` / `[…after…]` 标记不计入 1200 字符的原文窗口。

### `raw=true`

原生模式会把 `include_raw_candidates` 设为 `true`。返回的 `response` 保留后端字段（如 `raw_candidates`、`representatives`、`evidence_bundle`），同时加入统一的紧凑摘要字段。legacy 模式保留后端完整 `hits`，并加入紧凑摘要字段。

## MCP 行为

- `initialize` 只回显白名单版本：`2024-11-05`、`2025-03-26`、`2025-06-18`；缺失或不支持的版本回落到 `2024-11-05`。
- `serverInfo.name` 保持 `qaq-query`；`QAQ_TOOL_NAME` 只改变业务工具名。
- `tools/list` 公布配置工具名，`tools/call` 只接受该名称，输出 `tool` 返回实际配置名。
- 工具参数错误返回 JSON-RPC `-32602`。
- HTTP、网络、超时或后端响应解析等工具执行错误返回 `result.isError=true`，错误详情放在 `content` 文本中，不再统一包装成 `-32603`。

## 运行与测试

```bash
node --check qaq-arch/omkc-plugins/qaq-query/server.mjs
node --test qaq-arch/omkc-plugins/qaq-query/server.test.mjs
```

直接运行 `node qaq-arch/omkc-plugins/qaq-query/server.mjs` 会从 stdin 读取 MCP JSON-RPC；作为模块导入时不会启动 stdio 服务。
