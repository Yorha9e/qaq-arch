# QAQ Arch

`qaq-arch` 是 QAQ Agent 的新架构实验实现，用于验证服务端治理、异步任务、快照索引、租户隔离、运维审计与插件契约。

当前状态：内部演示门通过；生产门未通过，真实容量、成本、生产证书与 SLO 仍属于后续工作。

## 组件

| 组件 | 职责 |
|---|---|
| `qaqd` | API / Query 平面、鉴权、PolicySnapshot、query embedding、EvidenceBundle |
| `qaq-worker` | 唯一事实写者、job/outbox、ingest、feedback、索引与快照发布 |
| `qaq-index` | raw candidates、folded representatives、fetch、不可变快照 |
| `qaqctl` | 运维、审计、迁移、备份恢复与 admin API |
| `internal/plugin` | transport-neutral Plugin Core 契约 |
| `omkc-plugins/qaq-query` | MCP stdio 适配器，支持 native/legacy 双模式 |

## 架构

```text
Client / Plugin
      │
      ▼
   qaqd ──────► qaq-index
      │
      ▼
  qaq-worker
      │
      ▼
 SQLite/WAL + jobs/outbox + snapshots + audit chain
```

## 构建与测试

```bash
go build ./...
go test ./...
go vet ./...
```

仓库包含：

- Protobuf / OpenAPI / JSON Schema；
- 三进程运行脚本与 smoke；
- mTLS、迁移、备份恢复、回滚演练；
- Plugin 0.2.0 源码、测试与真实栈报告；
- M1–M4-5 实施报告与内部演示门证据。

## 文档入口

- `HANDOFF.md`
- `HANDOFF-M4-5-CLOSEOUT.md`
- `docs/ARCHITECTURE.md`
- `docs/CONTRACT-BASELINE.md`
- `docs/AUDIT.md`
- `docs/PLUGIN-0.2.0-IMPLEMENTATION-REPORT.md`
- `delivery/RELEASE-GATE.md`

## 边界

- 当前不是生产就绪系统；
- 生产门 blocked，M4-4 真实容量与成本 deferred；
- Plugin 是 MCP stdio 适配器，不等于 Plugin Host；
- 旧架构 `qaq-agent` 作为行为等价基线与迁移对照保留在独立仓库。
