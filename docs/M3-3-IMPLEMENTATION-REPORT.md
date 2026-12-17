# M3-3 实施报告：Resolve 指纹重定位与 PolicySnapshot 契约统一

> generated_at：2026-12-05
> status：`verified / p0_p1_clear`
> baseline：`29b53bc` + 未提交的 M3-1/M3-2 工作树
> 范围：只修改 `qaq-arch/`；未修改 `qaq-agent/` 生产代码、配置或历史结果；未 commit、未 push。

## 1. 目标

- 移植旧 anchor 四级重定位与 quote 指纹语义，覆盖 `resolved/drifted/unresolved`。
- 统一 PolicySnapshot 的 Go、Protobuf、JSON Schema 形状，并增加交叉审计。
- 为旧 `qaq-agent/config.toml` 的检索/召回配置提供严格 TOML profile 迁移适配与 golden。

## 2. 已完成实现

### 2.1 Anchor 纯函数与 golden

- 新增 `internal/anchor/`：SourceRef 解析、16 rune quote 指纹、四级重定位、状态择优与 retrieve `anchor_state`。
- 保持旧语义：指纹生成侧 TrimSpace、比较侧保留原始 quote，大小写与首尾/内部空白均敏感、非法 block 静默为 0、跨块摘录重定位取首个匹配。
- `QuoteSuffix` 不参与四级 resolve，只用于 retrieve `anchor_state`。
- 新增旧实现 overlay 导出器与 `tests/parity/golden/resolve-golden.json`，新实现逐 case 对拍 state/entry/note。

### 2.2 Index 与 HTTP resolve 接入

- `FetchEvidenceRequest.resolve_quote` presence 启用锚点重定位；空字符串表示仅按位置解析。
- SourceRef 选择器在 index 同 path 候选上运行四级重定位；稳定 evidence/entry/fetch_handle 选择器只做摘录校验，不静默换条目。
- `FetchEvidenceRequest.visibility` 由 qaqd 从 claims 解析，index 对候选与精确选择器统一过滤，避免租户级请求扩到其他项目。
- 普通 fetch 保持精确选择与多匹配 409；resolve 的 drifted/unresolved 均返回 HTTP 200，OpenAPI 已移除 resolve 的 409 死契约。
- `index.Item` 附加保存 `block_idx/quote_prefix/quote_suffix`；旧 artifact 缺字段时从 SourceRef 回填 block，指纹缺失退化为正文比较。
- qaqd 不再用可能截断的正文做子串判定；非法 index resolve state 失败关闭为 503；空 section SourceRef 正确回填 path。

### 2.3 PolicySnapshot 三契约统一

- 采用扁平 canonical 形状，Go JSON tag、Protobuf 字段与 JSON Schema 对齐。
- `min_sim` 从 `RecallPolicy` 移到 `PolicySnapshot` 顶层；`RecallPolicy` 编号 12 reserved。
- `SearchRequest.min_sim` 改为 optional double，保留显式 0 覆盖；index 资格门使用独立 `minSim`，缺省 0.55 仅旧内部客户端兼容。
- TOML 浮点旋钮接受整数写法，`min_sim = 0` 与 `bm25_theta = 1` 可正常加载。
- `Resolve` 保留所选 base profile 的 `policy_id`，不同身份即使旋钮相同也有不同 `config_hash`。
- 删除 schema 中无运行时对应的 `compiled_at/profile_chain/max_files/allowed_formats/allow_legacy_scope_less/require_expected_state_version`。
- 新增 `m3_policy_snapshot_parity`，校验 proto↔schema↔Go 字段/类型/必填项/默认值、Go→Proto 投影与 OpenAPI SchemaVersion 默认值。
- 默认 `config_hash` golden 已固定；非有限 `NaN/Inf` 在 policy 与 index 两侧拒绝。

### 2.4 旧 config 迁移

- 新增 `LegacyConfigToProfile` 与 `ConvertLegacyConfig`。
- 只迁移 `[retrieval]`、`[recall]` 和 `[credit].context_budget`；其他段显式忽略。
- 保留旧默认值语义：`top_k/min_sim` 非正值回退，recall 数值非正值回退，`bm25_k/bm25_theta` 保留显式 0。
- `context_budget` 按旧有效语义只取 `[credit].context_budget`，缺省 6；`[retrieval].context_budget` 是旧死代码，不参与迁移。
- 未知策略字段、未知 credit 根键、重复键、类型错误失败关闭；超出新 PolicySnapshot 边界的旧值拒绝迁移并指出字段。
- 新增 `internal/policy/testdata/legacy-config.toml` 与 `legacy-profile.toml` golden。

## 3. 关键决策

- [decision] 四级 resolve 只用 prefix + 原文包含，不引入 suffix，保证旧实现对拍。
- [decision] SourceRef 允许重定位；evidence_id/entry_id+version 是稳定选择器，只校验 quote，不静默改选条目。
- [decision] `drifted` 与 `unresolved` 都是 200 + state；409 只保留给普通 fetch 的裸 SourceRef 歧义。
- [decision] PolicySnapshot 扁平化；`min_sim` 单源放在顶层，SearchRequest 通过 optional 字段传递。
- [decision] 旧 config 适配仅覆盖 PolicySnapshot 子集，不迁移 llm/storage/server/feishu/bench 等运行时配置。

## 4. 独立审查与修复

首轮独立审查发现 4 个 P1 与若干 P2，无 P0。已修复：

- resolve 候选未按 claims visibility 过滤 → FetchEvidenceRequest 增加 visibility，qaqd/index 全链路过滤。
- `/v1/resolve` OpenAPI 仍声明 409 → 删除死契约并同步架构文档。
- `policy_id` 编译后恒为 default → 保留所选 base profile 身份并纳入 config_hash。
- TOML 浮点旋钮拒绝整数写法 → `min_sim/bm25_theta` 接受 int64。
- Go→Proto 投影缺审计 → 新增全字段投影对拍。
- OpenAPI/JSON Schema SchemaVersion 默认值分叉 → 统一为 `"1"` 并纳入审计。
- legacy credit 未知键与 context_budget 优先级 → 未知键失败关闭，按旧有效语义只取 credit、缺省 6。
- 空 section SourceRef、fetch_handle resolve、真实 indexserver HTTP 集成与 unresolved smoke → 已补实现和测试。
- 复核新增 P2：Go→Proto 布尔哨兵值改为 true，避免 proto3 默认 false 掩盖漏映射；补多匹配 SourceRef 在 resolve 模式返回 200 + 当前版本的 HTTP 断言。

独立复核结论：P0=0、P1=0；原 anchor 与 PolicySnapshot findings 全部关闭。剩余 accepted P2 为旧内部客户端 `min_sim` 缺省兼容、旧配置越界失败关闭、历史 golden 的 `min_sim` 仍全为 0.55 的覆盖残余，以及历史/外部直写空 scope 的理论可见性分歧。

接受的 P2 边界：

- `SearchRequest.min_sim` 缺省按 0.55，仅用于旧内部客户端兼容；新 qaqd 必须发送编译值。
- 旧 config 超出新 PolicySnapshot 边界时拒绝迁移，避免静默改变行为。

## 5. 验证证据

首轮完整门禁已通过：

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/check.sh race
bash scripts/check.sh audit
bash scripts/smoke.sh
```

- `govulncheck`：代码受影响漏洞为 0。
- smoke：quote 命中 resolved、错误 quote drifted、缺失 SourceRef unresolved 均通过。
- 最终 `generate-check/check/test/parity/race/audit/smoke` 全门禁通过。
- 独立复核：P0=0、P1=0；剩余 accepted P2 已记录。

## 6. 已知边界

- resolve 候选来自当前 active index snapshot；未进入索引/没有向量的条目不参与 resolve。
- 旧 artifact 可通过 SourceRef 回填 block，但缺 quote 指纹时只能退化为正文包含判定。
- 旧 config 迁移是库函数与 golden，尚未提供 `qaqctl` 交互式迁移命令。
- 真实证书三进程 mTLS smoke 仍按用户决定延后到 M4 或上线前。
- 未实现 Knowledge Profile、产运 Timeline、知识抽取与多模态。

## 7. 下一步

1. 进入 M3-4 tenant expand/contract。
2. 先冻结 internal 保护清单与迁移状态机，再做 expand/backfill。
3. dual-read 对拍通过后才能 switch/contract。
4. 回滚演练与独立审查通过后进入 M3-5。

## 8. 产物索引

- `internal/anchor/`
- `internal/index/resolve_test.go`
- `internal/qaqd/resolve_test.go`
- `internal/qaqd/resolve_integration_test.go`
- `internal/qaqd/search_policy_test.go`
- `internal/policy/legacy.go`
- `internal/policy/testdata/`
- `internal/contractaudit/policy_snapshot.go`
- `tests/parity/golden/resolve-golden.json`
- `tests/parity/legacy/resolve_exporter_test.go`
- `api/proto/qaq/common/v1/common.proto`
- `api/proto/qaq/index/v1/index.proto`
- `api/schemas/policy-snapshot.schema.json`
