# HANDOFF · QAQ M4-5 收口与交付阶段恢复索引

> generated_at：2026-12-06
> status：**M4-5 internal_demo_gate_verified / Plugin 0.2.0 real_stack_verified / plugin_bundle_packaged / production_gate_blocked / M4-4 deferred**
> 用途：上下文压缩后的第一入口；先读本文件，再按 §2 展开。
> 施工目录：`qaq-arch/`
> 当前提交：`2f453d1`
> 工作树：M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5/Plugin 0.2.0 改动未提交、未 push。
> 跨 Session handoff：`ho_c7ca29562789`（发往 `user-global`，等待交付侧接手）。

## 0. 30 秒恢复

- M1～M3 已完成；M4-1/M4-2a/M4-2b/M4-3 已验证。
- **M4-5 内部演示门已完成**：统一门禁、CI action SHA pin、供应链证据、依赖审批基线、交付包构建/校验与包内 smoke。
- M4-5 最终 23 个门禁命令退出码为 0（含 Plugin 门禁）；Python 单测 53 passed / 3 skipped；独立审查 P0=0、P1=0。
- **Plugin 0.2.0 源码已完成**：native `/v1/search` + legacy `/v1/retrieve` 双模式；Node 20/20、真实三进程 `v1`/`auto`/`legacy` 均通过；omkc 全局安装为 `qaq-query-arch`，工具名 `query_arch`，与旧版 `query` 并存；同一后端真实调用对照均 HTTP 200。
- **M4-4 仍 `deferred`**：等待真实业务场景/复赛数据，不以合成数据补写容量结论。
- **M5 规模演进与 SaaS 缝隙同样 `deferred`**：等待真实触顶证据或明确业务需求。
- **生产门仍 `blocked`**：缺真实容量/成本数据、生产证书生命周期、干净提交上的 CI 发布候选。
- 当前不是生产就绪；未自动 commit/push。

## 1. 当前状态

- Git：`master`，HEAD `2f453d1`；上述阶段改动仍在工作树。
- 最近报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`。
- Plugin 报告：`docs/PLUGIN-0.2.0-IMPLEMENTATION-REPORT.md`。
- 阶段总结：`docs/PHASE-SUMMARY-M4-5-2026-12-06.md`。
- 发布门报告：`var/release-gate-report.json`。
- Plugin 真实栈报告：`var/plugin-smoke-report.json`。
- 供应链证据：`var/release-evidence/`。
- 最终交付包：`dist/qaq-delivery-dev-20261206T091007Z/`。
- manifest SHA-256：`3d0a66781749367ce417a2cf0906aadf1e6131fa99b5a5436b99b609addefe4e`。
- 新旧 Plugin bundle：`../delivery/qaq-plugin-bundle-20261206T094041Z.zip`，32,279 bytes，SHA-256 `7b6c3a526191fcc56842d224de65bd6044f8d7b7cc332d60055b406babeab73e`。
- 下一阶段：交付侧/最小闭环基于 Plugin 源码准备可验证 Compose 与演示素材；架构侧不提供 Dockerfile/Compose。

## 2. 读取顺序

1. 本文件。
2. `docs/M4-5-IMPLEMENTATION-REPORT.md`（最近证据、纠偏与边界）。
3. `docs/PLUGIN-0.2.0-IMPLEMENTATION-REPORT.md`（双模式 Plugin 与真实栈证据）。
4. `omkc-plugins/qaq-query/README.md`（Plugin 源码与兼容性）。
5. `delivery/RELEASE-GATE.md`（演示门/生产门检查表）。
6. `HANDOFF.md`（详细实现地图与 M4 工作包）。
7. `HANDOFF-DELIVERY.md`（交付侧入口）。
8. `docs/DEPENDENCY-POLICY.md`（依赖审批与供应链基线）。
9. `docs/ROADMAP-M3-M5.md` §M4、`docs/IMPLEMENTATION-PLAN.md` §M4。

## 3. 已定架构与不要重开的决策

- 首版单机内部服务，单组织多项目；预留 SaaS 演进缝隙。
- 三进程：`qaqd` API/Query、`qaq-worker` 唯一写者、`qaq-index` 检索；SQLite/WAL 事实源。
- 对外 HTTP/JSON + OpenAPI，对内 gRPC/Protobuf；tenant/project/org 隔离。
- PolicySnapshot 与 KnowledgeProfileSnapshot 分离；默认 `engineering_v1`。
- 默认 `/v1/retrieve` golden 不变。
- M4-5 只关闭内部演示门；不把演示门表述为生产门。
- manifest 校验是清单/内容自洽性检查，不是密码学签名。

## 4. 下一阶段动作

1. 交付侧/最小闭环基于 Plugin 0.2.0 源码与 `plugin-smoke.py` 准备可验证 Compose；架构侧不提供 Dockerfile/Compose。
2. 补演示语料包、验收报告与交付文档；Plugin 视频暂不启动。
3. 用户明确后再 commit/push，并在干净提交上运行 CI 发布候选。
4. 真实业务数据到位后补 M4-4，再评估生产门与 M5。
5. 契约或行为变更必须先回架构 session 评审。

## 5. 红线与边界

- 不修改 `qaq-agent/` 生产代码、历史结果或其他 session 文档。
- 不自动 commit/push；提交与发布需用户明确授权。
- 不引入 Postgres/Kafka/Kubernetes/外部向量库，除非有触顶证据与单独审批。
- 不绕过 worker 单写、qaqd 只读、tenant/project/scope 隔离与事件链。
- 不把 M4-3 备份表述为增量备份或跨文件事务。
- 架构侧不提供 Dockerfile/Compose；可验证 Compose 由最小闭环基于源码准备。
- Plugin 是 MCP stdio 适配器，不是 qaq-arch Plugin Host。
- 不宣称生产就绪；M4-4、生产证书生命周期与生产门仍未完成。

## 6. 快速复验

```bash
node --test omkc-plugins/qaq-query/server.test.mjs
python scripts/plugin-smoke.py
python scripts/release_gate.py --dry-run
python -m unittest scripts/test_release_gate.py delivery/scripts/test_package.py
python scripts/audit_static.py
python delivery/scripts/package.py --verify dist/qaq-delivery-dev-20261206T091007Z
git diff --check
```

完整复验使用 `python scripts/release_gate.py --version dev`；干净工作树发布候选使用 `--require-clean`。
