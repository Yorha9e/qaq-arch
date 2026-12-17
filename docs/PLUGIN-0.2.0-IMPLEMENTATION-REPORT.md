# Plugin 0.2.0 实施报告：新架构原生 + 旧架构兼容

> generated_at：2026-12-06
> status：**implemented / real_stack_verified**
> 范围：`qaq-arch/omkc-plugins/qaq-query/` 双模式 MCP stdio Plugin、Node 单测、真实三进程冒烟与门禁接入。
> 不在本轮范围：Plugin Host、视频素材、Dockerfile/Compose、安装/升级/回滚手册、M4-4、M5。

## 1. 目标与决策

- [fact] qaq-arch `internal/plugin/` 是契约/握手层，没有可执行 Plugin Host。
- [decision] 新增 `qaq-arch/omkc-plugins/qaq-query/`，版本 `0.2.0`，明确标注 `dual-mode: qaq-arch native /v1/search + legacy /v1/retrieve`。
- [decision] 工具名继续使用 `query`，保持 Harness 调用习惯；通过 `QAQ_API_MODE=auto|v1|legacy` 选择协议。
- [decision] `auto` 优先原生 `/v1/search`，仅 404/405 回退 legacy；400/401/403/500 等权威错误不静默回退。
- [decision] 架构侧只提供 Plugin 源码与验证；Dockerfile/Compose 由最小闭环提供，视频暂不启动。

## 2. 实现内容

### 2.1 双模式请求

- native：`POST /v1/search`，发送 `schema_version/context/query_text/k/include_raw_candidates`。
- legacy：`POST /v1/retrieve`，保持旧插件请求形状。
- native context 支持 tenant/project/policy/knowledge profile；legacy 作用域来自 token claims。

### 2.2 紧凑证据

- 默认前 6 个 hit，每个 hit 最多 1200 字符查询词窗口。
- 支持英文词与 CJK 2-gram 摘录。
- native 保留 `evidence_id/chunk_id/entry_id/source_ref` 与治理字段：tenant、canonical、alias、conflict、date、folded、document、supersedes、rank、text hash、fetch handle 等。
- legacy 保留旧字段并补治理字段；缺失值不伪造。
- native 响应保留后端权威 `context`、index/policy version、request/trace ID、citations 与 snapshot fact seq。

### 2.3 MCP 行为

- `initialize` 只回显支持协议版本，否则回落 `2024-11-05`。
- 参数错误返回 JSON-RPC `-32602`；工具执行错误返回 `result.isError=true`。
- stdout 仅输出 JSON-RPC，不混入日志。

## 3. 真实架构验证

`python scripts/plugin-smoke.py` 实际执行：

- 构建四二进制；
- 启动 worker → index → qaqd；
- ingest 全虚构 Markdown；
- 通过 stdio 调用 Plugin；
- 验证 `v1`、`auto`、`legacy` 三种模式。

实测结果：

- `v1`：HTTP 200，`/v1/search`，2 hits，2 source_refs；
- `auto`：HTTP 200，实际落到 `/v1/search`，2 hits，2 source_refs；
- `legacy`：HTTP 200，`/v1/retrieve`，2 hits，2 source_refs；
- 报告：`var/plugin-smoke-report.json`。

## 4. 门禁与 CI

- Node 单测：20/20 通过。
- omkc 全局安装：`<HOME>/.omkc/plugins/managed/qaq-query-arch`，注册 ID `qaq-query-arch`，工具名 `query_arch`；旧版 `qaq-query` 保留为 `query`。
- 同一 qaq-arch 后端真实调用对照：旧版 `query` → legacy `/v1/retrieve`，2 hits；新版 `query_arch` → auto 落 native `/v1/search`，2 hits；两者均 HTTP 200。
- `plugin-test` 已纳入统一门禁，位于 `plugin-smoke` 前。
- `plugin-smoke` 已纳入统一门禁，位于 `smoke-mtls` 后。
- CI 固定 Node `24.18.0`，`actions/setup-node` 固定完整 SHA。
- 静态审计校验 OpenAPI 端点、Plugin/manifest 版本一致、Plugin Host 免责声明、`node --test` 门禁引用与顺序。

## 5. 纠正记录

| 旧实现/结论 | 新证据 | 新结论 | 影响 |
|---|---|---|---|
| 紧凑 hit 只保留检索字段 | 治理矩阵要求 canonical/alias/conflict/date 等对外可见 | 补齐 native/legacy 治理字段 | P1 关闭 |
| request 回显入参租户/策略 | legacy 实际作用域来自 token claims | legacy 回显 null + scope_source=token_claims；native 使用后端权威 context | P1 关闭 |
| 插件单测未进门禁 | CI 只跑 plugin-smoke | 新增 plugin-test，Node 单测进入统一门禁 | P1 关闭 |
| 静态审计只查插件文件存在 | 端点/版本/免责声明可能漂移 | 增加契约耦合断言 | P1 关闭 |

## 6. 独立审查

- 首轮：P0=0、P1=4。
- 修复后复验：**P0=0、P1=0，APPROVE**。
- 残留 P2：stdio 串行队列、响应体大小/总超时、manifest 相对路径、固定端口、交付包未包含 Plugin 源码等；不阻断本轮源码交付。

## 7. 产物索引

- Plugin 源码：`omkc-plugins/qaq-query/server.mjs`
- 启动清单：`omkc-plugins/qaq-query/kimi.plugin.json`
- Node 单测：`omkc-plugins/qaq-query/server.test.mjs`
- 使用说明：`omkc-plugins/qaq-query/README.md`
- 兼容性：`omkc-plugins/qaq-query/COMPATIBILITY.md`
- 真实冒烟：`scripts/plugin-smoke.py`
- 冒烟报告：`var/plugin-smoke-report.json`

## 8. 边界与下一动作

- 本 Plugin 是 MCP stdio 适配器，不是 qaq-arch Plugin Host。
- 未启动视频素材；Dockerfile/Compose 不在架构侧范围。
- 未修改 `qaq-agent/`，未自动 commit/push。
- 下一动作：交付侧/最小闭环基于该源码与验证命令准备可验证 Compose 和演示素材。
