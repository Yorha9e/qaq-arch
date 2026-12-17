# QAQ Arch 架构与信任边界

> status: `construction_baseline`
> scope: 三进程组件、搜索同步链、上传异步链、信任边界与故障域
> 权威基线：`docs/CONTRACT-BASELINE.md`、`HANDOFF.md`、`README.md`
> 说明：本文描述已批准的架构；M1 垂直切片与 M2 召回/文档 parity 已落地，生产能力仍以实施计划门禁为准。

## 1. 状态与证据标签

- `[fact]` M1 已交付 Protobuf/OpenAPI/JSON Schema、Go module、三进程与 qaqctl 垂直切片；M2 已完成旧链路 golden 对拍、召回缓存/倒排、版本与文档一致性；`make generate-check/check/test/parity/race/audit/smoke` 已通过。来源：`docs/M1-IMPLEMENTATION-REPORT.md`、`docs/M2-IMPLEMENTATION-REPORT.md` 与当前工作树。
- `[decision]` 首版采用同机、可拆机的三进程隔离：`qaqd` 负责 API/Query，`qaq-worker` 负责写入与构建，`qaq-index` 负责召回与快照服务。来源：`docs/CONTRACT-BASELINE.md` §1、§4、§8。
- `[decision]` SQLite/WAL 是事实源；worker 是唯一事实写者，qaqd 每个请求使用独立只读事务。来源：`docs/CONTRACT-BASELINE.md` §8。
- `[decision]` 新写路径异步 job；旧 `/v1` 同步写接口只保留一个发布周期。来源：`docs/CONTRACT-BASELINE.md` §1、§6、§7。
- `[open]` resolve 指纹重定位、真实 embedding、大文件上传、SSO、文档 ACL、Postgres/ANN/Kafka 仍不属于当前闭环。来源：`docs/M2-IMPLEMENTATION-REPORT.md` §5。

## 2. 三进程组件图

```mermaid
flowchart LR
    Client["客户端 / Plugin Core / 旧 Harness"]
    Ops["qaqctl / admin API"]

    subgraph QAQD["qaqd 进程：API / Query 平面"]
        HTTP["HTTP/JSON `/v1`<br/>OpenAPI 3.1 + schema_version"]
        AuthN["AuthN / AuthZ<br/>Bearer Claims + PolicySnapshot"]
        Query["Query Service<br/>query embedding + EvidenceBundle"]
        Legacy["旧同步适配<br/>SubmitJob wait=true<br/>仅一个发布周期"]
        Reader["FactReader<br/>每请求独立只读事务"]
        Admin["Admin API<br/>复用应用服务"]
    end

    subgraph WORKER["qaq-worker 进程：写入 / 构建平面"]
        Jobs["jobs / lease / retry<br/>outbox + dead letter"]
        Ingest["ingest / upload / feedback<br/>事实写入与投影"]
        Embed["document embedding"]
        Builder["snapshot build<br/>固定 fact_seq"]
        Writer["FactWriter<br/>BEGIN IMMEDIATE 单写"]
    end

    subgraph INDEX["qaq-index 进程：检索平面"]
        IndexAPI["gRPC IndexService<br/>Search / Fetch / GetSnapshot"]
        Recall["五路召回 / RRF / 资格门<br/>正典优先折叠 + stable tie-break"]
        Active["active snapshot<br/>原子指针切换"]
        Fetch["FetchEvidence / FetchDocument<br/>tenant/project/org 强制授权"]
    end

    Embedding["外部 Embedding 端点"]
    DB[("SQLite / WAL<br/>事实源")]
    Store[("SnapshotStore<br/>artifact + manifest")]
    Telemetry["OTel collector + JSONL trace"]

    Client -->|TLS + Bearer| HTTP
    HTTP --> AuthN
    AuthN --> Query
    AuthN --> Legacy
    HTTP -->|job status 只读| Reader
    Legacy -->|gRPC mTLS：SubmitJob| Jobs
    Query -->|query embedding| Embedding
    Query -->|gRPC mTLS：Search| IndexAPI
    Query -->|gRPC mTLS：Fetch/Resolve| Fetch
    IndexAPI --> Recall
    Recall --> Active
    Fetch --> Active

    Jobs --> Ingest
    Ingest --> Embed
    Embed --> Embedding
    Ingest --> Writer
    Builder --> Writer
    Builder -->|artifact + manifest| Store
    Writer -->|唯一写者| DB
    Reader -->|只读 snapshot| DB
    IndexAPI -->|pull + checksum 校验| Store
    Active -->|加载成功后切换| Active

    Ops -->|admin scope + mTLS| Admin
    Admin --> Jobs
    Admin --> Active
    Query --> Telemetry
    Writer --> Telemetry
    IndexAPI --> Telemetry
```

### 2.1 组件职责

| 组件 | 允许做的事 | 明确禁止做的事 |
|---|---|---|
| `qaqd` | 鉴权、解析 `policy_id`、计算 query embedding、调用 index、装配 EvidenceBundle、只读 job/fact、旧同步适配 | 写事实、执行 checkpoint、重复折叠、index 故障时静默返回空结果或旧快照 |
| `qaq-worker` |  claim job、`BEGIN IMMEDIATE` 写事实/事件/outbox/job、embedding、构建与发布 snapshot、反馈投影 | 让 qaqd 代写、跨租户查找 `prev_hash`、重算 internal 历史 ID/hash/seq |
| `qaq-index` | 五路召回、RRF、资格门、折叠、稳定排序、snapshot 加载与 active 切换、fetch；启动时只读恢复 durable active pointer | 依赖 embedding 端点、接受裸 SourceRef 跨租户访问、加载未校验 artifact、静默忽略损坏 active pointer |
| `qaqctl` | 通过 admin API/应用服务执行 doctor、verify-chain、retry、snapshot status/rollback、config validate/reload；本地 backup create/verify/restore | 绕过应用服务直接改库或绕过权限；远程触发未鉴权文件操作 |
| Plugin Core | 薄适配 Trae/MCP/Harness，传递身份与错误信封 | 获得 admin scope、本地静默降级、把 terminal error 改成成功 |

## 3. 搜索同步链

```mermaid
sequenceDiagram
    autonumber
    participant C as Client / Plugin
    participant D as qaqd
    participant F as SQLite FactReader
    participant E as Embedding
    participant I as qaq-index
    participant O as OTel / JSONL

    C->>D: GET/POST /v1 retrieve/search + Bearer + request context
    D->>D: AuthN/AuthZ + 解析 policy_id + PolicySnapshot
    D->>F: 开启独立只读事务，第一次读取建立 snapshot
    F-->>D: policy / visibility / job-fact 一致性视图
    D->>E: query embedding（tenant/model/version/dimension 隔离缓存）
    alt embedding 失败或维度不匹配
        E-->>D: 503 embedding_unavailable / 504 embedding_timeout
        D-->>C: 权威错误信封；不调用 index；不读旧快照
    else embedding 成功
        D->>I: gRPC Search(context, query_text, query_vec, policy, k)
        alt qaq-index 不可用
            I-->>D: index_unavailable
            D->>C: 503；失败关闭，不返回空结果或未校验快照
        else index 成功
            I->>I: 召回 / RRF / qualified 过滤 / 折叠 / stable tie-break
            I-->>D: raw_candidates + representatives + index_version + fact_seq
            D->>D: 权限复核 + CitationEnvelope + EvidenceBundle 装配
            D-->>C: 200 + schema_version + evidence/citations
        end
    end
    D->>O: trace（不含原始 query/token label）
```

冻结语义：

- `search_inline_text_max_chars` 默认 `0`，保持旧 `/v1/retrieve` 完整正文行为；只有显式 profile 大于 `0` 才截断。来源：`docs/CONTRACT-BASELINE.md` §3。
- `raw_candidates` 不带正文；`representatives` 已由 qaq-index 完成 `qualified` 过滤并带治理元数据。来源：`docs/CONTRACT-BASELINE.md` §4。
- qaqd 只做权限复核与 EvidenceBundle 装配，不重复折叠。来源：`../qaq-agent/bench-results/analysis/接口冻结-架构演进-2026-12-05.md` §3.1。
- fetch/resolve 强制 tenant/project/org 权限；裸 SourceRef 只在当前授权上下文允许。普通 fetch 多匹配返回 `409 ambiguous_source_ref`；resolve 模式在可见候选上确定性重定位，`drifted/unresolved` 均返回 200 + state。来源：`docs/CONTRACT-BASELINE.md` §5。

## 4. 上传异步链

```mermaid
sequenceDiagram
    autonumber
    participant C as Client / Plugin
    participant D as qaqd
    participant W as qaq-worker
    participant F as SQLite / WAL
    participant E as Embedding
    participant S as SnapshotStore
    participant I as qaq-index

    C->>D: 上传/写入请求 + Idempotency-Key + expected version/seq
    D->>D: AuthN/AuthZ + 规范化 payload + 传播 deadline
    D->>W: gRPC SubmitJob(wait=false)
    W->>F: BEGIN IMMEDIATE：幂等查找/创建 job + event + outbox
    alt 新幂等键
        F-->>W: job created
        W-->>D: job_id
        D-->>C: 202 + job_id（不承诺立即可读）
    else 同键同请求
        F-->>W: 已存在 job_id
        W-->>D: 原 job_id
        D-->>C: 202 + 原 job_id
    else 同键不同规范化请求
        F-->>W: 409 idempotency_conflict
        W-->>D: 409 idempotency_conflict
        D-->>C: 409；不得创建新 job
    end

    C->>D: GET /v1/jobs/{job_id}
    D->>F: 只读事务查询 job 状态
    F-->>D: created/uploading/uploaded/committed/...
    D-->>C: JobStatus

    W->>F: claim job + lease + attempts
    W->>W: uploading → uploaded → committed → validating
    W->>F: BEGIN IMMEDIATE：事实 + event + outbox + job 同事务提交
    W->>E: document embedding
    E-->>W: vectors（模型/维度校验）
    W->>W: ingesting → indexing；按固定 fact_seq 构建
    W->>S: 写 artifact + manifest（checksum/schema/dimension）
    W->>I: 发布通知 / index 拉取
    I->>S: pull artifact
    I->>I: checksum/schema/dimension 校验 → loaded → active
    I-->>W: active index_version
    W->>F: job succeeded（仅在对应 snapshot active 后）
    C->>D: 轮询 job
    D-->>C: succeeded + fact_seq + index_version + state_version
```

```mermaid
stateDiagram-v2
    [*] --> created
    created --> uploading
    uploading --> uploaded
    uploaded --> committed
    committed --> validating
    validating --> ingesting
    ingesting --> indexing
    indexing --> succeeded
    created --> failed
    uploading --> failed
    uploaded --> failed
    committed --> failed
    validating --> failed
    ingesting --> failed
    indexing --> failed
    created --> cancelled
    uploading --> cancelled
    uploaded --> cancelled
    committed --> cancelled
    validating --> cancelled
    ingesting --> partial
    indexing --> partial
    indexing --> failed
    succeeded --> [*]
    failed --> [*]
    partial --> [*]
    cancelled --> [*]
```

异步链不变量：

- 幂等键作用域冻结为 `(tenant_id, actor_or_service_identity, job_type, idempotency_key)`；幂等命中先于 expected version/seq 检查。来源：`docs/CONTRACT-BASELINE.md` §6。
- 非上传 job 从 `committed` 或 `validating` 开始；ingest 只有索引 active 后才能 `succeeded`。来源：`docs/CONTRACT-BASELINE.md` §6。
- transient 错误退避重试；权限/格式/校验错误不重试；超过上限进入 dead letter 并保留诊断。来源：`docs/CONTRACT-BASELINE.md` §6。
- 旧同步适配使用 `SubmitJob(wait=true)`；超时返回 `504 + job_id`，客户端可用同一幂等键找回 job。来源：`docs/CONTRACT-BASELINE.md` §7。
- job 状态在线查询由 qaqd 通过 `FactReader` 只读完成；`GetJob` RPC 仅作为 worker/运维内部接口。来源：`../qaq-agent/bench-results/analysis/接口冻结-架构演进-2026-12-05.md` §1.5。

M3-1 实现补充：

- create 在 worker 内原子创建 `upload_sessions/upload_files + 预留 upload_commit job + event/outbox`；qaqd 不写 SQLite。
- 文件 artifact 由 worker 写入 `[upload].root` 的唯一文件，metadata 提交后才对外可见；commit 前重新校验 size/SHA-256/manifest。
- `ClaimJob` 跳过 `created/uploading/uploaded`，只有 committed 后 worker 才执行 normalize/ingest/index。
- partial 先发布已成功事实的 snapshot，再进入 terminal partial；admin retry 回到 validating 并按文件进度续跑。
- 发布在 index builder 同一只读事务内选择当前租户事件水位，避免并发写后使用过期 fact seq。
- tenant_id/upload_id 写入前按路径分量校验，artifact 不能逃出 upload root。
- M3-1 是整文件幂等重传，不支持 Range；单文件 32MiB 硬上限来自 unary gRPC 边界。

M3-2 实现补充：

- 同租户已提交写 job 按创建顺序串行；retryable 错误指数退避，超过上限 dead letter。
- feedback/regression/rollback 只写 shadow 投影与事件链，不改 retrieval facts；`applied_to_runtime=false`。
- entry upsert/edit 先 embedding 后事务写 entry/chunk/vector/relation，snapshot active 后 succeeded。
- `job_effects` 让崩溃重试复用已提交效果；`jobs.state_version` 与 `revision` 分离。

## 5. 信任边界

```mermaid
flowchart TB
    subgraph UNTRUSTED["不可信执行环境"]
        Browser["浏览器 / Trae / MCP Host"]
        Plugin["Plugin Core 薄适配"]
    end

    subgraph EDGE["边缘边界：qaqd"]
        TLS["TLS + HTTP/JSON"]
        Bearer["Bearer / Claims<br/>tenant/project/org/scopes"]
        Policy["policy_id → PolicySnapshot<br/>禁止请求覆盖旋钮"]
    end

    subgraph SERVICE["服务身份边界：强制 mTLS"]
        D["qaqd"]
        W["qaq-worker"]
        I["qaq-index"]
    end

    subgraph DATA["数据边界"]
        DB[("SQLite/WAL")]
        SS[("SnapshotStore")]
    end

    subgraph OPS["运维边界"]
        CTL["qaqctl / admin API"]
        OTEL["OTel / JSONL / metrics"]
    end

    Browser -->|TLS + Bearer| TLS
    Plugin -->|TLS + Bearer| TLS
    TLS --> Bearer
    Bearer --> Policy
    Policy --> D
    D -->|mTLS + service identity| W
    D -->|mTLS + service identity| I
    W -->|唯一写者| DB
    D -->|每请求只读事务| DB
    W -->|写 artifact/manifest| SS
    I -->|pull + checksum| SS
    CTL -->|admin scope + mTLS| D
    D --> OTEL
    W --> OTEL
    I --> OTEL
```

| 边界 | 身份 | 强制规则 |
|---|---|---|
| Client → qaqd | 静态 Bearer/Claims | 至少验证 `subject/tenant_id/projects/orgs/scopes/global_write/all_access`；普通 Plugin 不能获得 admin scope |
| qaqd ↔ qaq-worker | mTLS service identity | 生产强制；`insecure_dev` 只能显式开发模式，绑定 loopback，启动时告警 |
| qaqd ↔ qaq-index | mTLS service identity | 生产强制；Search/Fetch 都携带完整 context 与 policy 版本 |
| qaqd/qaq-index → SQLite | 进程本地文件权限 + 应用授权 | qaqd/qaq-index 只读；worker 单写；fetch 不接受裸 SourceRef 跨租户 |
| worker → SnapshotStore | 服务身份 + 文件权限 | manifest 必须含 checksum；index 加载前校验 schema/dimension |
| qaqctl/admin → 应用服务 | admin service identity | 复用应用服务与审计，不允许绕过权限直接改库 |
| telemetry | 内部运维身份 | 原始 query/token 不进 metrics label；trace 同时写 JSONL 与 OTel |

开发模式守卫：

- `insecure_dev` 必须同时满足 `deployment.environment = "dev"`、所有监听地址为 loopback、配置中显式声明；任何条件不满足都拒绝启动。
- `local_cert` 仅用于本机开发/测试，证书不进入仓库。
- `production` 必须使用 `mtls`，不得静默降级。来源：`docs/CONTRACT-BASELINE.md` §1；`../qaq-agent/bench-results/analysis/接口冻结-架构演进-2026-12-05.md` §9.1。
- 当前只实现文件式证书加载与真实本地 mTLS smoke；签发、轮换、吊销、秘密管理与运行中热加载未实现，边界与 runbook 见 `docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。

## 6. 故障域

```mermaid
flowchart TB
    subgraph FD1["FD-1：qaqd 进程域"]
        D["API / Query / 旧同步适配"]
    end
    subgraph FD2["FD-2：worker 进程域"]
        W["jobs / outbox / embedding / snapshot build"]
    end
    subgraph FD3["FD-3：index 进程域"]
        I["recall / fetch / active snapshot"]
    end
    subgraph FD4["FD-4：持久化域"]
        DB[("SQLite/WAL")]
        SS[("SnapshotStore")]
    end
    subgraph FD5["FD-5：外部依赖域"]
        EMB["Embedding endpoint"]
        OTEL["OTel collector"]
    end

    D -->|只读| DB
    W -->|单写| DB
    W -->|写 artifact| SS
    I -->|读 artifact| SS
    D --> EMB
    W --> EMB
    D --> OTEL
    W --> OTEL
    I --> OTEL
```

| 故障域 | 探测信号 | 冻结行为 | 影响半径 | 恢复动作 |
|---|---|---|---|---|
| FD-1 qaqd | `/healthz`、`/readyz`、进程退出 | 不提供 API；worker/index 可继续处理已入队工作 | 所有在线请求不可用，已提交事实不丢 | 重启无状态 qaqd；客户端按权威错误/传输失败规则处理 |
| FD-2 worker | job lease 过期、`/readyz` 失败、写 RPC 503 | 新写返回 `503 worker_unavailable`；qaqd 不本地写事实；读取继续使用已提交快照 | 写路径暂停，已 active 的读路径可用 | 重启 worker，回收 lease，按幂等键继续；dead letter 人工诊断 |
| FD-3 index | Search/Fetch 503、`/readyz` 失败 | 失败关闭；不返回空结果、旧证据或未校验快照 | search/fetch/resolve 不可用，写 job 可停在 indexing | 修复或回滚 index；发布失败时保留旧 active snapshot |
| FD-4 SQLite/WAL | 打开/事务失败、busy timeout、fact store 503 | 事实读写失败关闭；不静默丢事件 | 依赖事实源的读写均受影响 | 恢复 WAL/备份；按 tenant verify-chain；验证 snapshot 与 fact_seq |
| FD-4 SnapshotStore | checksum/schema/dimension 校验失败 | 拒绝加载，保留旧 active snapshot | 新索引发布暂停，旧 active 继续服务 | 按 `(tenant_id, fact_seq, index_version)` 幂等重建/重试 |
| FD-5 Embedding | 超时、503、模型/维度不匹配 | query 返回 503/504；ingest transient 重试；不使用旧向量静默兜底 | query 与写路径的 embedding 阶段受影响 | 恢复端点；校验模型版本与维度；按幂等键重试 |
| FD-5 OTel | exporter 错误 | JSONL trace 继续；不把 telemetry 失败变成业务错误 | 可观测性降级，不影响 correctness | 恢复 collector；缓冲/补传策略另行实现 |

## 7. 一致性与发布不变量

1. 每个 qaqd 请求的第一次读取建立 SQLite read snapshot，后续 entries/relations/events/jobs 查询复用同一快照。来源：`docs/CONTRACT-BASELINE.md` §8。
2. worker 使用 `BEGIN IMMEDIATE`，事实、事件、outbox、job 状态在同一事务提交。来源：`docs/CONTRACT-BASELINE.md` §8。
3. 事件链按 tenant 计算 `SHA256(payload || 0x1f || prev_hash)`；`prev_hash` 只在同 tenant 查找；internal 历史链不重算。来源：`docs/CONTRACT-BASELINE.md` §8。
4. snapshot 发布状态为 `building → artifact_written → publishing → loaded → active`；失败保留旧 active snapshot。来源：`docs/CONTRACT-BASELINE.md` §8。
5. index 激活成功后，worker 先在 SQLite `active_snapshots` 持久化 pointer，再写 completed 审计；pointer 失败时 job 不成功。qaq-index 启动时只读恢复该 pointer，损坏时失败关闭。
6. 备份使用 SQLite 一致快照与不可变 artifact 文件束；恢复先校验 checksum/integrity，再写入目标路径。operator runbook 见 `docs/BACKUP-RESTORE.md`。
7. 回滚只承诺 expand 后兼容 schema 内的路由/feature flag/snapshot 回滚；不承诺旧二进制读取新 schema，也不删除已提交事实。来源：`../qaq-agent/bench-results/analysis/接口冻结-架构演进-2026-12-05.md` §7。
