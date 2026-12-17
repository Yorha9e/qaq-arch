# ADR：Knowledge Profile Snapshot 与文件制 Provider

> generated_at：2026-12-05
> status：`design_baseline / pending_contract_approval`
> 输入：`ho_11ab69deabc1`、`ho_4fee754a1782`
> 权威契约：`../../delivery/02-产运Profile契约与模板-2026-12-05.md`
> 模板：`../../delivery/templates/knowledge-profile.template.toml`、`engineering_v1.toml`、`product_ops_v1.toml`
> 范围：只落架构设计与分阶段方案；不修改生产代码，不宣称已实现。

## 1. 结论

接受“统一 canonical 模型 + 可替换治理 Profile”的方向，但做三项约束：

1. `KnowledgeProfileSnapshot` 独立于检索 `PolicySnapshot`，两者同时进入请求上下文、缓存键、trace 与审计。
2. Profile 只是 canonical 事实的投影/映射/信号绑定层，不新建事实存储、credit 公式或第二套状态机。
3. 当前 `qaq-arch` **没有运行时 `credit/signals/liveness` 实现**；只有 `qaq-agent` 的旧纯函数基线。Phase A 前必须先移植这些基线并建立 golden parity，否则 Profile 的 credit binding 没有可复用执行点。

## 2. 当前事实

- `internal/policy` 已有 TOML Profile Loader、default→tenant→project 覆盖、版本、config_hash 与原子 reload，见 `internal/policy/policy.go`。
- `RequestContext` 目前只有 policy 字段，没有 knowledge profile 字段，见 `api/proto/qaq/common/v1/common.proto`。
- `internal/feedback` 已有单一 shadow 投影、regression、rollback、stale binding，但没有 Profile 选择、字段映射或信号提供器。
- `qaq-arch` 当前没有 `internal/credit`、`internal/signals`、`internal/gov/liveness` 运行时包。
- 旧 `qaq-agent` 已有 `credit-v1`、signals 映射与 liveness 状态机，见 `../../qaq-agent/internal/credit/credit.go`、`../../qaq-agent/internal/signals/signals.go`、`../../qaq-agent/internal/gov/liveness.go`。
- 当前 TOML parser 不支持模板使用的 `[[timeline.distance_bands]]` array-of-tables，见 `internal/policy/toml.go`。

## 3. 决策

### 3.1 两类 Snapshot 分离

- `PolicySnapshot`：检索与传输策略，保持现有职责。
- `KnowledgeProfileSnapshot`：治理视图与信号绑定，独立版本与 config_hash。
- `RequestContext` 增加 additive 字段：
  - `knowledge_profile_id`
  - `knowledge_profile_version`
  - `knowledge_config_hash`
- 旧请求缺少 Profile 时，服务端解析默认 `engineering_v1`；不得静默切换 `product_ops_v1`。

### 3.2 文件制 Provider

- 目录：`deploy/knowledge-profiles/`。
- 格式：严格 TOML，UTF-8，未知字段失败关闭。
- 覆盖顺序：default→tenant→project。
- Provider 接口：

```go
type Provider interface {
    Load(ctx context.Context, tenantID, projectID, profileID string) (*Snapshot, error)
    Reload(ctx context.Context) error
}
```

- MVP 只实现 `FileProfileProvider`；DB Provider 留到后续，不改变 Snapshot 与治理引擎。
- Reload 先完整校验所有文件，再原子替换当前状态；失败保留旧 Snapshot。

### 3.3 共享包边界

建议新增：

- `internal/kprofile`：Snapshot、编译、校验、映射、投影、Provider 接口与文件实现。
- `internal/governance`：从旧 `qaq-agent` 移植的纯 `credit-v1`、signals、liveness 基线；首版只做纯函数与 golden，不接入在线召回。
- `internal/timeline`：Phase B 的 Business Timeline 距离与事件查询；Phase A 只定义接口。

Profile 编译/投影放共享包，不放在 qaqd 或 qaq-index 私有逻辑中。

### 3.4 canonical 存储继续复用

- `NormalizedDocument` 的 Markdown/正文继续进入现有 upload/ingest → entries/chunks/vectors。
- `KnowledgeCard` 首版映射为 entries + metadata + relations，不新建 card 表。
- `TimelineEvent` 写入现有 tenant event chain，使用版本化 typed payload；不新建第二事件链。
- Profile 不持有独立事实副本，不改变原始 SourceRef、content_hash 或事件 seq/hash。

### 3.5 投影应用点

- qaq-worker：只写 canonical 事实、事件与资产引用；不按 Profile 写副本。
- qaq-index：继续返回 canonical snapshot 与召回结果；Phase A 不按 Profile 物化多份索引。
- qaqd：解析 KnowledgeProfileSnapshot，在 canonical 检索结果之后做字段投影、输出裁剪与信号绑定。
- 如果未来 Profile 需要影响召回资格或 top-k，必须另立契约与 parity 门；当前 Profile 不改变五路召回/RRF。
- Plugin：只传递 `profile_id` 与业务工具参数，不获得任意覆盖 Profile 规则的能力。

## 4. KnowledgeProfileSnapshot 契约

### 4.1 Go 形状

```go
type Snapshot struct {
    SchemaVersion   string
    ProfileID       string
    ProfileVersion  string
    ConfigHash      string
    TenantID        string
    ProjectID       string
    VisibleFields   []string
    HiddenFields    []string
    ProtectedFields []string
    FieldMappings   map[string]string
    StatusMapping   map[string]string
    Timeline        TimelineConfig
    Liveness        LivenessConfig
    Credit          CreditBindings
    Defaults        Defaults
    Compatibility   CompatibilityConfig
}
```

### 4.2 Protobuf / JSON Schema

- 在 `qaq.common.v1` 新增 `KnowledgeProfileSnapshot` message。
- 新增 `api/schemas/knowledge-profile-snapshot.schema.json`。
- 新增 `api/schemas/knowledge-profile.schema.json` 描述 TOML 编译后的配置形状，或使用等价 JSON Schema 做配置校验。
- Protobuf、Go、JSON Schema 必须字段一致；`internal/contractaudit` 增加交叉审计。
- `config_hash` 与 Policy hash 分开计算，覆盖 visibility/mapping/status/timeline/liveness/credit/defaults/compatibility。

### 4.3 默认响应兼容

- 默认 `engineering_v1` 下 `/v1/retrieve` 的响应字段、顺序、正文与 credit 行为必须逐字等价。
- 默认请求不强制在旧响应中新增 Profile 字段；Profile 元数据通过 trace、审计和可选的新版本响应暴露。
- 显式选择 Profile 时必须返回其 ID/version/config hash，便于客户端固定版本。

## 5. 编译与校验

Loader 必须拒绝：

- 未知根字段/表字段、缺失必填根字段、非法 ID/version；
- 隐藏 protected 字段；
- 映射到不存在的 canonical 字段；
- 映射到 `credit/trust_score/freshness_score` 等最终分数字段；
- 将 `recorded_at` 静默映射为 `effective_at`，或将 `meeting_date` 静默映射为 `confirmed_at`；
- Timeline bands 重叠、顺序错误、multiplier 超出 `[0,1]`、`max=-1` 不在末尾；
- Liveness priority 不完整、rule_version 非法；
- Credit formula 不是 `credit-v1`，或 source binding 不在允许集合；
- 默认工程 Profile 无法通过 golden parity。

TOML parser 需要扩展 `[[array-of-table]]` 与嵌套数组支持；优先扩展现有 strict parser，避免为本轮引入新依赖。若后续确认解析复杂度不可控，再单独审批 TOML 库。

## 6. Credit / Signals / Liveness 接入

### Phase 0：先移植纯基线

- 移植 `credit-v1` 公式、signals 映射、liveness 状态与转换校验到 `qaq-arch` 纯函数包。
- 建立旧实现对拍 golden，默认权重与档位不变。
- 不在 Phase 0 修改在线召回、生成或 `/v1/retrieve` 行为。

### Phase A：Profile bindings

- `engineering_v1`：
  - fresh_source=`entry_status`
  - anchor_source=`anchor_state`
  - identity projection
- `product_ops_v1`：
  - fresh_source=`business_timeline`
  - anchor_source=`source_precision`
  - 隐藏 Git/CI 字段
- Profile 只选择信号来源，不修改 credit 权重。
- 缺失覆盖输出 `NOT_COVERED`，中性 `unknown_fresh=0.6` 必须同时带 coverage 标记。

## 7. 缓存、Trace、审计与回滚

- 缓存键必须包含：
  - policy_id/policy_version/policy_config_hash
  - knowledge_profile_id/knowledge_profile_version/knowledge_config_hash
- trace 记录两类 Snapshot 版本；原始 query/token 仍不得进入 metrics label。
- Profile 相关事件、job effect、benchmark 结果记录 Profile 版本。
- Reload 失败保留旧 Snapshot；回滚通过重新固定旧 Profile 版本完成。
- 历史事件保留原始元数据，可按事件记录的 Profile 版本重放。
- Phase A 不物化 Profile 专属索引，因此不存在 Profile snapshot rollback；只回滚配置指针。

## 8. qaqd / qaq-index / worker / Plugin 接入点

| 组件 | Phase A | Phase B/C |
|---|---|---|
| qaqd | 解析双 Snapshot、上下文字段、输出投影、trace/cache/audit | 产运字段视图、Timeline 信号、显式 Profile 响应 |
| qaq-index | 保持 canonical 召回，不感知 Profile 规则 | 仅在性能证据出现后评估 Profile 视图缓存 |
| qaq-worker | 写 canonical 事件；记录 Profile 版本 | `knowledge_extract`、TimelineEvent、asset_refs |
| Plugin | 可传 `profile_id`，不能覆盖规则 | 产运 skill、抽取/确认/Timeline 工具 |

## 9. 分阶段实施计划

### Phase 0：治理基线移植

- 移植 credit/signals/liveness 纯函数。
- golden parity、单元测试、文档边界。
- 退出条件：旧新逐字等价，默认行为不变。

### Phase A1：Profile 契约与文件 Loader

- 扩展 TOML parser 支持 array-of-tables。
- 实现 `kprofile` Snapshot、编译、校验、FileProvider、原子 reload。
- 落地 `engineering_v1` identity Profile 与 `product_ops_v1` 配置示例，但**不启用产运行为**。
- 退出条件：模板可加载、非法配置失败关闭、config_hash 稳定。

### Phase A2：上下文、审计与默认 parity

- Protobuf/JSON Schema/Go 契约与交叉审计。
- qaqd 解析双 Snapshot，cache/trace/audit 绑定 Profile。
- 默认 `/v1/retrieve` 与 credit golden parity。
- 退出条件：旧响应逐字等价，缓存隔离与 reload 回滚测试通过。

### Phase B：产运 mini-suite

- Business Timeline 事件查询与距离档位。
- `product_ops_v1` 信号绑定与字段投影。
- 星火/潮汐/灯塔 mini-suite + 对抗题。
- 退出条件：状态、冲突、过期隔离、SourceRef 与 Profile 版本可审计。

### Phase C：抽取与多模态

- 新增 `knowledge_extract` job。
- SourceAdapter/Normalizer、KnowledgeCard/TimelineEvent、asset_refs。
- PDF/Office/图片/音频/视频样例。
- 退出条件：抽取可追溯、资产不进入索引、成本与质量有真实数据。

## 10. 对旧计划的修订

- M3-3 继续做 resolve 指纹与 `PolicySnapshot` 跨契约统一，不合并 KnowledgeProfile。
- 排期修订（2026-12-05）：初稿曾建议 M3-3 后插入 Profile；现调整为 M3-5 后新增 M3-6，先完成 tenant 迁移与治理审计，再集中完成 Phase 0/A，避免污染 M3-3/M3-4。
- M3-6 包含 Phase 0（credit/signals/liveness 纯函数与 golden）、Phase A1（TOML/Snapshot/FileProvider）与 Phase A2（上下文、审计、缓存与默认 parity）。
- `product_ops_v1`、Timeline、抽取与多模态放到 M4 生产基线后的可选业务扩展轨道，不阻塞 M4/M5；若业务要求提前，单独立项。
- 更新 `ROADMAP`、`IMPLEMENTATION-PLAN`、`CONTRACT-BASELINE`、`ARCHITECTURE`、`GO-INTERFACES` 与审计矩阵。

## 11. 风险

- **治理基线缺失**：qaq-arch 当前没有 credit/signals/liveness 运行时，必须先移植，不能直接绑定。
- **TOML parser 能力不足**：模板使用 array-of-tables，现有 parser 不支持。
- **投影位置影响语义**：Profile 只能改视图/信号，不能悄悄改变召回资格与 top-k。
- **缓存污染**：漏掉 Profile 版本会导致跨 Profile 结果串用。
- **范围膨胀**：产运 Profile、Timeline、抽取、多模态很容易吞掉 M3/M4。
- **数据不足**：当前缺少真实企业产运数据，不能宣称产运效果已达标。

## 12. 验收标准

- 默认 `engineering_v1` 下 `/v1/retrieve`、credit 与现有 golden 完全等价。
- Profile 文件严格校验，失败 reload 保留旧版本。
- Profile 不复制 canonical 存储，不改变 SourceRef/event chain。
- cache/trace/audit/benchmark 均包含两类 Snapshot 版本。
- 缺失覆盖显式 `NOT_COVERED`，不伪造 0 或高可信。
- `product_ops_v1` 隐藏 Git/CI 字段，Timeline 只降权、不直接判 STALE。
- 抽取事实可回指 SourceRef，资产引用不进入检索索引。
- 所有阶段有独立回滚与 parity 证据。
