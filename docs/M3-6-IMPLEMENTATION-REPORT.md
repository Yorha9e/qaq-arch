# M3-6 实施报告：Knowledge Profile Phase 0/A

> generated_at：2026-12-06
> status：`verified / p0_p1_clear`
> 范围：只修改 `qaq-arch/`；未修改 `qaq-agent/` 生产代码、配置或历史结果；未 commit、未 push。

## 1. 目标

- 移植 credit-v1、selection、signals、liveness 纯函数基线并建立旧实现对拍 golden。
- 实现独立 KnowledgeProfileSnapshot、严格 TOML 文件 Provider、校验与原子 reload。
- 将 Profile 身份接入 RequestContext、qaqd 输出投影、trace、reload 审计和幂等请求哈希。
- 默认 `engineering_v1` 下保持 `/v1/retrieve` 与现有 qaq-arch 输出逐字等价。
- 不改变五路召回/RRF，不物化 Profile 索引，不启用产运 Timeline 行为。

## 2. 关键决策

- Phase 0 只移植 credit-v1、selection、signals、liveness 纯核心；Trust/Fuse、pipeline gate 阈值、ApplyHumanLabel 的 manifest Normalize 尾部延后。
- 新增 `internal/toml` 严格子集 parser；现有 policy/config parser 行为不变。
- kprofile 独立于 PolicySnapshot；default→tenant→project，标量覆盖，表/数组/array-of-tables 整组替换。
- 服务端默认解析 `engineering_v1`；新式响应 context additive 输出 Profile 三元组；legacy `/v1/retrieve` 字节不变。
- Profile 身份进入 trace、reload 审计和 job 幂等请求哈希；job 哈希使用 `profile_id + knowledge_config_hash`，避免 version-only bump 破坏重放；不新增 jobs/uploads 列，不改 schema v8。
- qaqd 是只读进程，Profile reload 审计走 JSONL/OTel trace，不写 facts/events/outbox。
- 当前无响应缓存层；提供双 Snapshot `CacheKey` 组成函数作为缓存/身份接缝。

## 3. 已实现

### 3.1 Phase 0 治理纯函数

- 新增 `internal/governance/`：credit、selection、signals、liveness、vocab。
- `NewCalculator(Params)` + `DefaultParams()` 保留旧零值默认语义与公式、分支、Reason 字符串。
- 旧测试移植与 liveness 全分支、transition 矩阵、ValidateLiveness 错误分支补齐。
- 通过 overlay 从 qaq-agent 导出 194 个 governance golden cases，字符串全等、浮点 `1e-12`。
- `scripts/parity.sh` 纳入 governance golden。

### 3.2 严格 TOML 子集

- 新增 `internal/toml/`：table、array-of-tables、多行/嵌套数组、inline table、dotted/quoted key、BOM/CRLF、重复检测、资源限制。
- 语法错误带 file:line；不支持日期、多行字符串、非十进制整数，严格失败关闭。

### 3.3 kprofile Snapshot 与 FileProvider

- 新增 `internal/kprofile/`：Snapshot、canonical 词表、compile、validate、hash、Provider。
- 三个 delivery 模板均可加载；engineering/product_ops 部署文件与源模板逐字节一致。
- 校验覆盖未知字段、必填根字段、ID/version、visibility、mapping、status、timeline bands、liveness 七态、credit-v1 来源、defaults、compatibility。
- config_hash 固定：engineering `41105cee…`，product_ops `213190b8…`。
- FileProvider 先全量校验再 atomic.Pointer 发布；reload 失败保留旧状态。
- `[knowledge_profile]` 配置段可选，旧配置兼容。

### 3.4 A2 契约与 qaqd 接线

- RequestContext 增加字段 11/12/13；新增 KnowledgeProfileSnapshot Protobuf 与 JSON Schema。
- `m3_knowledge_profile_parity` 锁定 proto↔schema↔Go 投影、RequestContext 与 trace 字段。
- qaqd `buildContext` 单点解析双 Snapshot；默认 engineering，显式未知 fail closed。
- 新式响应 context 输出 Profile 三元组；legacy retrieve 不投影、不新增字段。
- 新增 qaqd 纯函数投影：默认 identity，非默认按 hide/protect/mapping/status_mapping 裁剪。
- `legacyAuthFor` 收口为 `governance.AuthFor`，由 retrieve golden 锁定默认行为。

### 3.5 身份、trace 与 reload 接缝

- 新增 `kprofile.CacheKey`，覆盖 policy/profile 六元组。
- jobs.Job 增加临时 Profile 身份字段；幂等请求哈希纳入 `profile_id + knowledge_config_hash`，不新增 DB 列。
- qaqd trace 增加 Profile 三元组；SIGHUP 同时尝试 migration 与 profiles reload。
- Profile reload 写 `knowledge_profile.reload_requested/applied/failed` trace，记录 old/new/retained 版本；telemetry 失败不影响 reload。

## 4. 已验证证据

已执行并通过：

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/smoke.sh
bash scripts/migration-drill.sh
bash scripts/check.sh race
bash scripts/check.sh audit
```

- governance golden：194 cases 全部通过。
- retrieve golden：A2 前 qaq-arch `/v1/retrieve` 原始响应字节不变。
- kprofile：三个模板加载、hash golden、reload 原子性与负例通过。
- qaqd：默认/显式 Profile、overlay、citation/resolve 投影、未知 fail closed、legacy golden 通过。
- 契约：`m3_knowledge_profile_parity` 与 generate-check 通过。
- 独立审查：首轮发现 3 个 P1 与若干 P2；修复后两路复核最终 P0=0、P1=0。
- `govulncheck`：代码受影响漏洞为 0。

## 5. 已知边界

- qaqd Profile reload 审计仅走 trace；`qaq-ops` 持久化 reload 审计留待 qaqctl/M4，避免破坏 qaqd 只读与 worker 单写。
- policy 与 profile 各自原子 reload，但跨 Provider 无事务；policy 成功、profile 失败时 policy 可能已更新。
- SIGHUP 重读 Profile 目录，但不会重建 `[knowledge_profile]` 的 tenant/project/default 映射；修改映射需重启。
- Profile 身份不落 jobs/uploads 列；当前只进入 RequestContext、trace 与幂等哈希。旧 job 使用旧哈希算法，跨版本复用幂等键可能需要兼容处理。
- 当前无响应缓存层；CacheKey 是后续缓存接缝，不代表已实现缓存。
- legacy `/v1/retrieve` 保持字节不变且不投影；启用租户 overlay 前需明确该兼容端点的治理策略。
- identity base Profile 自身声明 hide/mapping 时仍走 identity；overlay 会正常投影。
- product_ops_v1 仅配置示例；Timeline 信号、产运字段运行时、抽取与多模态未启用。
- Trust/Fuse、ApplyHumanLabel manifest Normalize、pipeline gate 阈值未移植。
- Windows 无法 SIGHUP，Profile 变更需重启；Unix SIGHUP 已接线。
- 真实证书、OTLP exporter、备份恢复、容量压测仍属于 M4。

## 6. 产物索引

- `internal/governance/`
- `internal/toml/`
- `internal/kprofile/`
- `internal/qaqd/projection.go`
- `internal/qaqd/profile_reload.go`
- `internal/contractaudit/knowledge_profile.go`
- `api/schemas/knowledge-profile-snapshot.schema.json`
- `deploy/knowledge-profiles/`
- `tests/parity/golden/governance-golden.json`
- `tests/parity/golden/retrieve-golden.json`

## 7. 下一步

1. 进入 M4 生产运维与发布加固。
2. M4 处理 Profile reload 持久化审计、跨 Provider reload 事务、legacy retrieve 治理策略与旧幂等哈希兼容。
3. 产运 Timeline、抽取与多模态仍为独立可选轨道，不阻塞 M4 核心运维门。
