# M2 实施报告：召回 parity 与文档一致性

> generated_at: 2026-12-05
> status: `parity_verified / m3_pending`
> 用户决策：真实证书 mTLS smoke 延后，优先推进召回 parity。
> Git：`master`，尚无提交；未修改 `qaq-agent/`。

## 1. 目标

在不改旧 `qaq-agent/` 的前提下，冻结并复现旧五路召回、RRF、资格门、正典折叠、治理元数据与文档行为：

```text
legacy qaq-agent → golden JSON
qaq-arch MemoryBackend → 同输入对拍
```

同时修复 M1 垂直切片中不影响编译、但会破坏真实知识语义的问题。

## 2. 已完成

### 2.1 召回引擎

- `min_sim` 从 PolicySnapshot 接入，不再硬编码 0.55；`min_sim=0` 保持真实零阈值。
- 标题使用 `path + section` 构建的 `Item.Title`，不再从 SourceRef 反解。
- 实体抽取移植旧 S-run 优化，并保留 20,000 条固定种子差分测试。
- entity/title/bm25 构建期倒排；dense/time 保持确定性全序。
- 召回引擎按不可变 snapshot 缓存，Search 不重复全量分词/抽实体；激活新版本时淘汰旧引擎。
- 保持 `dense → entity → title → time → bm25` 顺序、RRF 浮点累加顺序、chunk_id tie-break。
- proto3 全 false policy 视为显式全关；nil policy 使用默认全开。

### 2.2 事实、版本与文档

- `entries.quote_prefix/quote_suffix` 与 `relations.created_seq` 幂等迁移。
- Markdown frontmatter 支持 `alias_of`、`conflict_with`，校验标识符格式及同 tenant/project/scope 目标归属。
- 同 path 重新 ingest 实现 supersede：旧块降 historical、版本递增、写 `supersedes_id`。
- 删除块、状态撤回（deprecated）不再被幂等早退吞掉。
- supersede、anchor、document 键统一为 `(tenant, project, scope, path)`，跨项目/跨 scope 不互相污染。
- `chunks.status` 与 `entries.status` 同步。
- artifact 使用单个只读事务，并按 `fact_seq` 栅栏 entries/relations/events；历史 fact_seq 重建失败关闭。
- anchor 按同 project/scope/path 的 active/pending 指纹比对，产出 `resolved/drifted/unknown`。
- canonical 选择 alias 优先于 duplicate，再按 `to_id` 升序，消除 rowid 不确定性。
- 当前文档按 active/pending 每块最高版本重建；历史版本文档按 `<= version` 重建。
- 文档按全局 `block_idx` 输出，保持源文档顺序。
- Representative/FetchEvidence 返回 `document_id/current_document_version`，客户端可直接定位当前文档。

### 2.3 Fetch 与兼容适配

- `fetch_evidence_text_max_chars`、`fetch_document_text_max_chars`、`fetch_document_page_size` 真正生效。
- 分页使用有效页长 `min(page_size, max_chars)`，qaqd 与 index 偏移一致，避免静默丢正文。
- `text_sha256` 对完整页计算；`page_size/total_pages` 跨页稳定。
- path 跨项目歧义先按授权上下文过滤，多匹配返回 409。
- `ambiguous_source_ref` 在 HTTP 层返回 409。
- legacy `/v1/retrieve` 的 `auth` 与旧 `signals.AuthFor` 一致，optional meta 字段恢复 `omitempty`。
- RequestContext JSON Schema 补齐 `schema_version`，避免严格客户端拒收响应。

### 2.4 Golden 与 CI

- `tests/parity/legacy/` 是嵌套模块，旧链路导出器通过 `go test -overlay` 注入，不进入主模块依赖。
- `tests/parity/golden/golden.json` 固化 7 条 query 的 raw pool、hits_all、hits_qualified。
- `tests/parity/parity_test.go` 对比 pool 顺序、pool_size/folded、sim/rrf/bm25、matched_by、qualified、canonical/alias、conflict、anchor、date、SourceRef、代表顺序与正文。
- 新增 `make golden`、`make parity`，CI 增加 parity 门禁。

## 3. 验证证据

以下命令均在 `qaq-arch/` 实际执行并通过：

```text
bash scripts/export-legacy-golden.sh
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/check.sh race
bash scripts/check.sh audit
bash scripts/smoke.sh
```

结果：

- 旧链路 golden 导出：通过。
- Protobuf lint/generate/SHA-256 对比：通过。
- `go build ./...`、`go vet ./...`：通过。
- `go test ./... -count=1`：通过。
- `go test -race ./... -count=1`：通过。
- `go mod tidy -diff`、`go mod verify`：通过。
- `qaqctl contract audit`：通过。
- `govulncheck ./...`：代码受影响漏洞为 0。
- 三进程 smoke：通过。
- 独立 code review：M2 期间发现的 P0/P1 全部修复并复验，当前无 P0/P1。

## 4. 独立审查关闭项

- 分页截断丢正文与假 503。
- 删除块/状态撤回 no-op。
- 跨项目、跨 scope 同名 path 互相 supersede/anchor 污染。
- 关系目标标识符畸形、悬空、跨租户/项目回显。
- 当前版本文档残片、旧版混入被取代正文。
- 文档段落按 section 字母序重排。
- 客户端无法发现当前文档。
- canonical 非确定性、path 歧义、policy 归一化、引擎缓存增长、legacy 形状漂移。

## 5. 剩余 P2 与明确边界

- resolve 仍使用子串判定，尚未实现旧 anchor 的四级重定位与 quote 指纹漂移。
- PolicySnapshot JSON Schema 与 proto/Go 仍不同构，需在 M3/M4 统一或增加交叉审计。
- golden 当前覆盖默认旋钮、mixed/entity/version/date/latest/project/small-k；`bm25_theta`、`per_channel_k`、`pool_cap`、单路消融的旧新对拍仍由单测覆盖，未全部进入 golden。
- 历史 fact_seq 重建当前失败关闭；后续实现 entry 版本历史后再开放。
- 真实证书 mTLS 三进程互联 smoke 按用户决定延后。
- 两段式上传、完整 feedback/regression/rollback/entry edit、OTLP 导出、容量压测仍属 M3/M4。

## 6. 下一步

1. 进入 M3：两段式上传、反馈/回归/回滚、entry edit、租户 expand/contract 与回滚演练。
2. 在 M3 统一 PolicySnapshot schema/proto，并补 resolve 指纹重定位。
3. M4 再补真实证书互联、OTLP、备份恢复、故障演练与容量报告。
4. M5 仅在触顶证据或业务需要时启动规模演进与 SaaS 能力；详细任务见 `docs/ROADMAP-M3-M5.md`。

## 7. 产物索引

- 语义基线：`docs/M2-PARITY-PLAN.md`
- Golden：`tests/parity/golden/golden.json`
- 对拍测试：`tests/parity/parity_test.go`
- 旧链路导出器：`tests/parity/legacy/legacy_exporter_test.go`
- 召回实现：`internal/index/recall.go`、`entity.go`、`backend.go`
- 文档/快照实现：`internal/index/builder.go`
- 写路径：`internal/ingest/`
- 恢复入口：`HANDOFF.md`
