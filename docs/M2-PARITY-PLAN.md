# M2 召回 parity 施工基线

> generated_at: 2026-12-05
> status: `implemented / parity_verified`
> 上游基线：`../qaq-agent/internal/recall/**`、`../qaq-agent/internal/server/retrieve.go`
> 用户决策：真实证书 mTLS smoke 延后；先推进召回 parity。
> 实施证据：`docs/M2-IMPLEMENTATION-REPORT.md`

## 1. Parity 目标

- 五路召回、RRF、资格门、正典优先折叠、stable tie-break 与旧实现逐字/逐序一致。
- `raw_candidates` 对拍旧 `fusedPool`；`representatives` 对拍旧 hits 中最终合格的证据集。
- 旧 `/v1/retrieve` 返回全部折叠代表，资格门在客户端执行；新契约要求 qaq-index 在 representatives 输出前过滤 not-qualified。golden 同时保存 `hits_all` 与 `hits_qualified`，新侧与 `hits_qualified` 比。
- 默认 `search_inline_text_max_chars=0` 保持完整正文；显式截断单独验证回查。

## 2. 已冻结实现语义

### 2.1 召回

- `min_sim` 来自 PolicySnapshot；`0` 是有效阈值，不被改写。
- nil policy 使用默认全开；显式全 false policy 全关。
- 标题使用 `Item.Title = baseName(path) + " " + section`。
- 实体抽取使用旧 S-run 优化，六正则语义由差分测试保护。
- 通道顺序固定 `dense → entity → title → time → bm25`。
- entity/title/bm25 使用构建期倒排；引擎按 snapshot 缓存。
- 所有排序以 chunk_id 收尾；RRF/BM25 累加顺序不得改变。

### 2.2 事实与版本

- frontmatter 支持 `alias_of`、`conflict_with`；目标必须同 tenant/project/scope 且格式合法。
- 同 `(tenant, project, scope, path)` 重新 ingest 执行 supersede：
  - 变更块版本递增、旧块降 historical、写 `supersedes_id`；
  - 未变更块保留原版本；
  - 删除块降 historical；
  - status 变化即使正文不变也必须生效。
- `documentUnchanged` 比较 active/pending 块集合、文本与 status；只有完全一致才幂等早退。
- `chunks.status` 与 `entries.status` 同步。

### 2.3 Snapshot 与文档

- artifact 使用单个只读事务，entries/relations/events 均按 `fact_seq` 栅栏。
- 历史 fact_seq 重建当前失败关闭，避免静默缺块。
- canonical：alias 优先于 duplicate，再按 `to_id` 升序取首行。
- anchor：按 `(tenant, project, scope, path)` 的 active/pending 指纹比对。
- 当前文档：每个块取 active/pending 最高版本，按全局 `block_idx` 输出源序。
- 历史文档：按 `<= version` 重建当时视图。
- Representative/FetchEvidence 返回 `document_id/current_document_version`，客户端优先用该指针回查当前文档。

### 2.4 Fetch

- `fetch_evidence_text_max_chars`、`fetch_document_text_max_chars`、`fetch_document_page_size` 消费 PolicySnapshot。
- 有效页长 = `min(page_size, max_chars)`；qaqd 与 index 使用同一偏移口径。
- `text_sha256` 对完整页计算；`page_size/total_pages` 跨页稳定。
- path 跨项目歧义先按授权上下文过滤，多匹配返回 409。

## 3. Golden 对拍

- 不改 `qaq-agent/`：`go test -overlay` 将导出器注入旧 server 包。
- 导出器位于嵌套模块 `tests/parity/legacy/`，不进入主模块依赖。
- golden 输出到 `tests/parity/golden/golden.json`。
- 对拍字段：pool 顺序、pool_size/folded、rrf/bm25/sim、matched_by、qualified、canonical/alias、conflict、anchor、date、source_ref、代表顺序与正文。
- 命令：`make golden`、`make parity`。

## 4. 验收

- 逐路单测覆盖 tokenizer/entity/title/time/bm25/RRF/qualified。
- golden parity 通过。
- `generate-check/check/test/parity/race/audit/smoke` 全绿。
- 独立 code review 当前无 P0/P1。
- 文档明确 mTLS smoke 延后，不把 M2 表述为生产就绪。
