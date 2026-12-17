# QAQ 治理元数据矩阵

> generated_at：2026-12-05
> status：`m3_5_baseline`
> 适用范围：`qaq-arch` 的 ingest、entry write、index、qaqd 与审计链。
> 本文件是治理字段语义的单一事实源；契约实现与测试必须与本文一致。

## 1. 字段矩阵

| 字段 | 事实源 / 产生方 | 默认值 | 对外可见性 | 写入方 | 审计方 | 负例与边界 |
|---|---|---|---|---|---|---|
| `canonical_id` | `relations(relation IN ('alias','duplicate'))` 的 `to_id`，entry ID 空间 | `null` | search raw/representative、fetch evidence、legacy retrieve；resolve 与 legacy entries 不暴露 | ingest / entry 新建 | ingest / entry 事件载荷 | 目标必须同 tenant/project/scope；自指关系不算 alias |
| `alias` | 由 `canonical_id != "" && canonical_id != entry_id` 派生 | `false` | 同 `canonical_id` | index 派生 | snapshot artifact、trace | 不单独持久化；多正典目标按 `to_id` 升序取首个 |
| `folded_into` | 召回期折叠，记录代表项的 `chunk_id` | `null` | 仅 search raw candidate；representative 恒 `null` | index recall 派生 | snapshot artifact、trace | 与 `canonical_id` 的 entry ID 空间不同 |
| `conflict` | `relations(relation='conflict')`，读模型双向展开 | `false` | search raw/representative、fetch evidence、legacy retrieve | ingest / entry 新建 | ingest / entry 事件载荷 | 事实表单向存储，读模型对称；目标必须同 tenant/project/scope |
| `conflict_with` | conflict 关系对端 entry ID，排序去重 | `[]` | 同 `conflict` | index 派生 | snapshot artifact、trace | 不跨租户、项目或 scope |
| `anchor_state` | index 构建期与 fetch/resolve 期按锚点计算 | `unknown` | search、fetch、legacy retrieve；resolve 顶层 `state` | anchor/index 派生 | snapshot artifact、trace | 取值 `resolved/drifted/unresolved/unknown`；representative 排除 `unresolved` |
| `status` | `entries.status`，chunks 镜像 | `active` | search、fetch、resolve、legacy retrieve、legacy entries | ingest / entry / supersede | ingest / entry 事件载荷 | ingest 允许 `active/pending/historical/deprecated`；entry 写仅允许 `active/pending` |
| `version` | 新 entry 的初始版本；supersede 时由 store 递增 | `1` | search、fetch、resolve、legacy retrieve、legacy entries | ingest / entry / store | ingest / entry 事件载荷 | frontmatter 仅首次入库生效；已存在 entry 的写入版本是当前版本前置条件，不匹配 409 |
| `date` | `events.wall_ts` 按 `entries.created_seq` 派生，格式 `YYYY-MM-DD` | `null` | search、fetch、legacy retrieve、resolve；legacy entries 不暴露 | index 派生 | 间接依赖事件链 | `created_seq<=0` 或事件缺失时为 `null` |
| `source_type` | 请求与 frontmatter 的有效值 | `formal` | search、fetch、resolve、legacy retrieve、legacy entries | ingest / entry | ingest / entry 事件载荷 | 请求与 frontmatter 同时设置必须一致；取值 `formal/project_doc/meeting/chat` |

## 2. 端点可见性

| 端点 | canonical / alias | folded_into | conflict | anchor | status / version / date / source_type |
|---|---|---|---|---|---|
| `POST /v1/search` | raw 与 representative 均可见 | raw 有值；representative 为 `null` | 可见 | raw/representative 可见 | 可见 |
| `POST /v1/fetch/evidence` | 可见 | 不返回 | 可见 | 可见 | 可见 |
| `POST /v1/retrieve` | 可见 | 遵循旧 retrieve 形状 | 可见 | 旧 meta 可见 | 可见 |
| `POST /v1/resolve` | 不暴露 | 不返回 | 不暴露 | 顶层 `state` | entry 可见；`date` 可为 `null` |
| `POST /v1/entries` | 不暴露 | 不返回 | 不暴露 | 不暴露 | `status/version/source_type` 可见；`date` 不暴露 |

## 3. 写入与不可变语义

- `source_type` 与 `status` 是可在事件审计下更新的条目元数据。
- `alias/conflict` 在 M3-5 采用最小闭环：现有 entry ID 不可原地修改或删除；同内容变更返回 `409`，新增 entry 可设置。entry edit 未携带关系时继承旧值；空 `conflict_with` 在 wire 路径同样视为继承，M3-5 不提供清空语义。
- 历史关系不删除；entry supersede 不重算历史 ID、content hash、SourceRef、事件 seq/hash。
- `version` 不由客户端覆盖既有条目：新 entry 可声明初始版本；已存在 entry 的版本字段是期望当前版本，服务端递增产生新版本。
- `expected_entry_version` 与 entry payload 的版本前置条件必须同时生效；冲突返回 `409`。ingest 与文档 active/pending 的最大 version 比较，entry 写与目标锚点当前 version 比较。
- 已 historical 的内容不能被 ingest 或 entry_upsert 原地复活；返回 `409`。恢复方式是修改内容生成新 entry，或显式新建目标版本。

## 4. 审计要求

- ingest 事件必须记录最终 `status/version/source_type/alias_of/conflict_with`，并与事实行一致。
- entry 事件必须记录 `status/version/source_type/alias_of/conflict_with/superseded`。
- 写操作的事件与 outbox 同事务；配置、admin、迁移操作使用 `qaq-ops` 审计链，不修改 internal 历史链。
- qaqd trace 可关联 `request_id/trace_id/tenant_id/project_id/actor/policy_id/config_hash/job_id/index_version/snapshot_fact_seq`，原始 query/token 禁止入 metrics label 与 trace 字段。

## 5. 契约锁定

`internal/contractaudit` 的 `m3_governance_metadata_parity` 必须验证：

- Protobuf `RawCandidate/Representative` 与 `evidence-bundle.schema.json` 字段集、required、类型一致。
- qaqd `rawCandidateView/representativeView` JSON 字段集与 schema 一致。
- `status/source_type/anchor_state` 枚举一致。
- `status=active`、`source_type=formal`、`version=1`、`alias=false`、`conflict=false`、`conflict_with=[]` 默认值一致。
- raw `folded_into` 与 representative `folded_into=null` 的语义不被静默修改。
