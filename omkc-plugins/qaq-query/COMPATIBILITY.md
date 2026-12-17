# qaq-query 兼容性说明

版本：`0.2.0`

## 角色与边界

`qaq-arch/internal/plugin` 是 qaq-arch 的**契约层**，定义普通插件的 manifest、capability、scope 和 handshake 语义。本目录的 `server.mjs` 是 **MCP stdio 适配器**，不是该 Go 契约层的替代实现。

本插件不实现 Plugin Host，也不宣称 qaq-arch 的 Plugin Host 已实现。`kimi.plugin.json` 只描述 MCP 客户端如何启动 stdio 进程。

## 支持的后端

| 后端 | 接口 | 插件模式 | 说明 |
| --- | --- | --- | --- |
| qaq-arch 原生 API | `POST /v1/search` | `v1` | 推荐；返回 `representatives` 和 `evidence_bundle` |
| qaq-arch legacy 兼容层 | `POST /v1/retrieve` | `legacy` | 需要服务端启用 legacy 路由和相应迁移策略 |
| 旧 qaq-agent API | `POST /v1/retrieve` | `legacy` | 请求形状与旧插件一致 |

`auto` 模式先尝试原生 `/v1/search`，仅在 HTTP `404` 或 `405` 时回退到 `/v1/retrieve`。`400`、`401`、`403`、`500`、`503`、网络错误和无效 JSON 都不会触发静默回退。

## 地址与默认值

0.2.0 的默认配置面向 qaq-arch：

```text
QAQ_BASE_URL=http://127.0.0.1:18080
QAQ_TOKEN=dev-token
QAQ_API_MODE=auto
QAQ_TOOL_NAME=query
QAQ_TENANT_ID=internal
QAQ_POLICY_ID=default
QAQ_TIMEOUT_MS=120000
```

`QAQ_KNOWLEDGE_PROFILE_ID` 默认未设置。`QAQ_TIMEOUT_MS` 必须是正整数；`dev-token` 必须与部署端 `QAQ_TOKENS_JSON` 中配置的 token 一致。`QAQ_TOOL_NAME` 默认 `query`，必须匹配 `^[a-z][a-z0-9_]*$`。

旧架构用户需要显式覆盖 `QAQ_BASE_URL`，例如指向旧 qaq-agent 服务的 `8096` 端口。插件不会自动使用旧版的 `8096` 默认地址。

## 全局并存推荐配置

| 实例 | 工具名 | 关键配置 |
| --- | --- | --- |
| 旧版 qaq-agent | `query` | 保持旧配置，`QAQ_BASE_URL` 指向旧服务 |
| 本插件新架构实例 | `query_arch` | `QAQ_TOOL_NAME=query_arch`、`QAQ_BASE_URL=http://127.0.0.1:18080`、`QAQ_API_MODE=v1` |

两个实例不要同时使用 `query`。`serverInfo.name` 仍为 `qaq-query`；配置工具名只影响 `tools/list`、`tools/call` 和输出 `tool`。如果客户端要求 MCP 服务器实例 ID 全局唯一，还应分别配置实例 ID。

## 请求兼容性

### 原生 `/v1/search`

```json
{
  "schema_version": "1",
  "context": {
    "tenant_id": "internal",
    "project_id": "project-a",
    "policy_id": "default",
    "knowledge_profile_id": "profile-a"
  },
  "query_text": "example",
  "k": 20,
  "include_raw_candidates": false
}
```

- `project_id` 省略时发送空字符串。
- `knowledge_profile_id` 仅在存在时发送。
- 工具参数中的 tenant、policy、profile 覆盖环境变量。
- `raw=true` 映射为 `include_raw_candidates=true`。

### legacy `/v1/retrieve`

```json
{
  "query": "example",
  "filter": { "project_id": "project-a" },
  "k": 20
}
```

- 没有项目过滤器时发送 `filter: {}`。
- 不发送原生 context、tenant、policy 或 knowledge profile。
- legacy 后端如果不支持某个项目或 migration scope，可能返回 `404`；在显式 `legacy` 模式下该错误直接返回。

## 作用域回显

原生模式成功后，插件优先从后端 `evidence_bundle` / `context` 读取权威 `tenant_id`、`project_id`、`policy_id`、`knowledge_profile_id`、`config_hash`，回填 `request` 标量字段、`request.context` 和紧凑 `response.context`。调用参数只用于构造上游请求，不会覆盖后端权威值。

legacy 或 `auto` 回退到 legacy 时，`request.tenant_id`、`policy_id`、`knowledge_profile_id` 为 `null`，并返回：

```text
scope_applied=false
scope_source=token_claims
scope_note=legacy scope is derived from token claims
```

legacy 的租户和可见性作用域由 Bearer token claims 决定；插件不会把原生 context 参数当作已应用的 legacy 作用域。

## 响应兼容性

### 共同外层

两种模式都返回：

```text
api_mode / endpoint / tool / request / http_status / raw_response_bytes / response
```

紧凑 `response` 都包含 `hits`、`total_hits`、`returned_hits`、`excerpt_strategy`、`pool_size`、`folded`。

### 原生代表证据

原生 hit 来源于 `representatives`，保留：

```text
evidence_id
chunk_id
entry_id
source_ref
tenant_id
project_id
scope
status
source_type
anchor_state
version
qualified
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
matched_by
sim
rrf
bm25
text
text_truncated
text_chars
excerpt_start
excerpt_end
excerpt_strategy
```

紧凑响应额外保留 `context`、`index_version`、`policy_version`、`request_id`、`trace_id`、`citations`、`snapshot_fact_seq`。`context` 包含后端权威的 `tenant_id`、`project_id`、`policy_id`、`knowledge_profile_id`、`config_hash`；其余元数据优先来自 `evidence_bundle`，并与原生响应顶层字段互相补充。

### legacy hit

legacy hit 保持旧插件的字段形状，包括 `entry_ids`、`meta` 中映射出的来源字段、`sim`、`rrf`、`bm25` 和摘录字段，并补充 `tenant_id`、`auth`、`conflict_with`、`alias`、`canonical_id`、`date`。缺失标量为 `null`，缺失列表为 `[]`，不会用环境变量或输入参数伪造。旧 `/v1/retrieve` 契约没有强制 `evidence_id`；只有后端在 hit 顶层或 `hit.meta` 中提供该字段时，插件才会补充它。

### 文本与数量

- `k` 默认 `20`，保持旧插件 `1..50` 的范围；越界输入会收口。
- 默认紧凑输出前 6 个 hit。
- 每个 hit 最多展示 1200 个原文字符；连续 CJK 查询使用重叠 2-gram 选择窗口。
- `total_hits` 是后端返回的 hits/representatives 总数，`returned_hits` 是紧凑输出实际条数。
- `raw=true` 保留后端字段，同时附加统一紧凑摘要；legacy 的原始完整 hits 不会被摘录替换。

## 与 internal/plugin 规范工具 search_knowledge 的差异与映射

`internal/plugin` 的规范业务工具是 `search_knowledge`，对应 capability `search_knowledge`、required scope `knowledge:read`，输入使用 `query_text` 和 `include_raw_candidates`。本插件是 MCP stdio 适配器，工具名默认 `query`，可通过 `QAQ_TOOL_NAME` 配置为 `query_arch`；它并不实现该 Go 契约层的 handshake，也不是 `search_knowledge` 的逐字段等价实现。

| internal/plugin `search_knowledge` | qaq-query 配置工具 | 差异与映射 |
| --- | --- | --- |
| 工具名 `search_knowledge` | `QAQ_TOOL_NAME`，默认 `query` | 默认保持旧 MCP 客户端兼容；并存时新版推荐 `query_arch` |
| `query_text` | `query` | 同为必填自然语言查询 |
| `include_raw_candidates` | `raw` | 原生模式映射到 `/v1/search` 的同名请求语义 |
| `k`，`1..100` | `k`，`1..50` | 为兼容旧 MCP 插件收口到较小范围，默认均为 `20` |
| `project_id` | `project_id` | 原生 context 或 legacy filter |
| `index_version` | 不支持 | MCP 工具未暴露该参数 |
| `org_id` | 不支持 | MCP 工具未暴露该参数 |
| `visibility.include_global` | 不支持 | 原生可见性由后端 policy/token claims 决定 |
| `visibility.project_ids` | 不支持 | 仅支持单个 `project_id` |
| `visibility.org_ids` | 不支持 | MCP 工具未暴露该参数 |
| tenant/policy/profile context | 环境变量与可选工具参数 | `tenant_id`、`policy_id`、`knowledge_profile_id` 仅用于原生请求 |
| EvidenceBundle + citations | 紧凑 `response` + 原生 `citations` | 原生模式保留 citations；外层增加 MCP 执行元数据 |
| `knowledge:read` scope | 后端 Bearer token 鉴权 | 适配器本身不执行 capability/scope handshake |

因此，不能把配置工具（默认 `query` 或并存的 `query_arch`）的输入或输出直接当作 `search_knowledge` 的 wire schema。需要完整规范语义的调用方应使用 `internal/plugin` 契约层及其宿主集成，而不是假设本 MCP 适配器已经实现 Plugin Host。

## 迁移建议

1. 新架构部署先设置 `QAQ_API_MODE=v1`，确认 `/v1/search`、token、tenant、policy 和 profile 正确；与旧版全局并存时设置 `QAQ_TOOL_NAME=query_arch`。
2. 需要兼容回退时再改为 `auto`；只允许 `404/405` 触发回退。
3. 旧架构部署显式设置 `QAQ_BASE_URL` 和 `QAQ_API_MODE=legacy`，避免一次无用的原生探测。
4. 如果调用方依赖 `evidence_id`，优先使用 qaq-arch 原生模式；legacy 能否提供该字段取决于旧后端。
5. 不要把本 MCP 适配器当作 qaq-arch Plugin Host 或 `internal/plugin` handshake 的实现。
