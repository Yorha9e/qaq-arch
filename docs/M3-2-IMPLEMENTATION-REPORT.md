# M3-2 实施报告：写 Job 运行时与治理闭环

> generated_at：2026-12-05
> status：`m3_2_core_verified / m3_in_progress`
> 范围：`qaq-arch/`；未修改 `../../qaq-agent/` 生产代码、配置或历史结果。
> Git：从 `29b53bc` 开始的未提交工作树；未 commit、未 push。

## 1. 目标

闭合 M3 的写路径运行时与治理业务：

```text
qaqd async job / legacy sync adapter
  → worker claim + lease + retry/dead letter
  → feedback / regression / rollback / entry upsert/edit
  → 事实、事件、outbox、job effect 同事务
  → read-your-writes
```

本轮不引入分布式基础设施，不把 shadow 反馈变成检索事实或自动动作层。

## 2. 已完成

### 2.1 Job runtime

- 同租户已提交写 job 按创建顺序串行；不同租户可并行。
- `ClaimJobWithLease` 使用 `worker.lease_seconds`，不再固定 5 分钟。
- retryable 错误按 `worker.retry_base_ms / retry_max_ms` 指数退避，退避期间保留非终态并清除 lease。
- 超过 `worker.max_attempts` 进入 `failed + stage=dead_letter + dead_lettered=true`，诊断保留。
- admin retry 重置 attempts/lease/dead-letter，并写审计事件。
- lease owner + attempts epoch fencing，执行期 heartbeat 续租；失去租约的旧 owner 不再改写 job。
- `jobs.state_version` 与 `revision` 分离：前者是业务状态版本，后者是 job 行修订号。

### 2.2 Feedback / Regression / Rollback

- 新增 `internal/feedback` 纯函数包，移植旧 shadow 基线：
  - 五种反馈类型、target resolver、stale binding；
  - 整数回归门与严格 gate metrics schema；
  - 状态哈希、版本树、rollback、replay fail-closed。
- 新增 `feedback_states` 快速读模型与 `job_effects` 幂等效果表。
- worker 从 tenant 事件链重投影权威状态，事务内写事件、outbox、state、job effect。
- feedback succeeded 表示事件与投影已提交；不修改 entries/relations/chunks/vectors/index。
- regression job succeeded 表示门禁已评估；verdict=fail 不推进状态版本。
- rollback 只回移 scope shadow 指针，不删事件、不改检索事实；目标版本不存在返回 409。
- legacy 四字段反馈保留为 audit-only，不进入 scoped 状态。

### 2.3 Entry upsert/edit

- `entry_upsert`：同内容幂等；同锚点内容变化时 supersede 旧条目并递增文档版本。
- `entry_edit`：保留 scope/project/path/block 身份，文本/章节变化生成新版本并 supersede 旧条目。
- 先 embedding，后事务写 entry/chunk/vector/relation/event/outbox/job effect。
- `expected_entry_version` 冲突返回 409；崩溃重试不重复事实。
- 索引发布使用当前租户水位，snapshot active 后才 succeeded。

### 2.4 qaqd API

- `POST /v1/jobs` 支持 `ingest/feedback/regression/rollback/entry_upsert/entry_edit`。
- 旧同步适配实现 `/v1/feedback`、`/v1/feedback/regression`、`/v1/feedback/rollback`。
- `/v1/entries` 实现 `get/search/upsert/edit`；get 走 qaqd 只读事实，search 走 qaq-index。
- 请求侧校验 scope、policy、gate metrics、entry 格式与版本前置条件。
- 契约补齐 `FeedbackMetrics.schema_version`、`RegressionPayload.state_version`、独立 `EntryWrite` schema。

## 3. 验证证据

以下命令均在 `qaq-arch/` 实际执行并通过：

```text
bash scripts/generate.sh --check
bash scripts/check.sh check
bash scripts/check.sh test
bash scripts/parity.sh
bash scripts/check.sh race
bash scripts/check.sh audit
bash scripts/smoke.sh
```

结果：

- Protobuf/OpenAPI/JSON Schema 生成与审计：通过。
- build/vet/test/parity/race：通过。
- `go mod tidy -diff`、`go mod verify`：通过。
- `govulncheck`：代码受影响漏洞为 0。
- 三进程 smoke 新增：legacy feedback、entry upsert job、发布后检索可见。
- 新增测试覆盖：租户顺序、自定义 lease、owner fencing、heartbeat、续租错误不吞终态、退避、dead letter、regression pass/fail、global/org scope、rollback、legacy audit-only、stale binding、治理重试幂等、entry canonical ID/edit section/version conflict/retry。

## 4. 独立审查

- 首轮发现 4 个 P0/P1：typed scope 解析、非 canonical entry ID、edit 章节身份、lease 过期重复执行；均已修复并补复现测试。
- 复验发现心跳把续租调用错误误判为租约丢失；已区分 `renewed=false` 与 `err!=nil`，并给续租增加 attempts epoch。
- 复验结论：原 4 项关闭，新增 P1 已修复；当前 P0/P1 清单为空。

## 5. 明确边界

- 反馈投影当前通过事件链重算，O(chain)；增量持久化投影留待后续性能证据驱动。
- `qaqctl` 尚未增加 feedback replay/gate/rollback 子命令。
- 真实证书 mTLS、OTLP、备份恢复、容量压测仍属 M4。
- M3-1 的 Range/断点续传、structured、artifact 物理清理仍未完成。
- 同租户严格串行是 correctness 优先的当前策略；吞吐优化不能破坏写顺序。
- 若续租语句持续失败且执行超过一个租约周期，job 会等待租约过期后重领；事实库恢复后自愈，运维可显式取消。该降级边界记录为 P2。

## 6. 下一步

1. 根据独立审查结论关闭 P0/P1，并复验全门禁。
2. 收口 qaqctl feedback replay/gate/rollback 运维入口。
3. 返回 M3-1：Range、structured、artifact 清理与保留策略。
4. 推进 M3-3：resolve 指纹重定位与 PolicySnapshot 跨契约统一。

## 7. 产物索引

- 纯反馈引擎：`internal/feedback/`
- 治理持久化：`internal/store/governance_store.go`
- 治理 worker：`internal/worker/feedback.go`
- 条目写入：`internal/ingest/entry.go`、`internal/worker/entries.go`
- qaqd 新异步入口：`internal/qaqd/governance.go`
- qaqd 旧同步适配：`internal/qaqd/legacy_governance.go`
- 运行时：`internal/store/jobs_store.go`、`internal/worker/runner.go`
- 测试：`internal/worker/governance_test.go`、`internal/worker/entries_test.go`、`internal/qaqd/governance_test.go`
- 恢复入口：`HANDOFF.md`
