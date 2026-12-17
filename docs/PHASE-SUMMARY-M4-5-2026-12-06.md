# 阶段总结：M4-5 发布与供应链加固收口

> generated_at：2026-12-06
> status：**M4-5 completed / delivery_next / M4-4 deferred / M5 deferred**
> 适用范围：`qaq-arch/` 新架构施工线
> 生产状态：**not_production_ready**

## 1. 目标

在 M4-4 真实容量数据尚未到位的情况下，先完成可独立验证的发布与供应链加固：

- 统一演示门与 CI 全门禁；
- action/工具版本固定；
- 依赖审批与供应链证据归档；
- 四二进制交付包构建、校验与包内 smoke；
- 诚实区分内部演示门与生产门。

## 2. 完成项

- [fact] 新增 `scripts/release_gate.py`，统一编排 21 个门禁命令并生成 JSON 报告与证据目录。
- [fact] CI action 固定到完整 commit SHA；CI 使用 `--require-clean`，超时 60 分钟，同 ref 取消旧运行。
- [fact] 交付包支持 `SOURCE_DATE_EPOCH`、目标 GOOS 后缀、source tree/dirty 记录与 manifest 自洽校验。
- [fact] `--require-clean` 覆盖普通 dirty、assume-unchanged 与 skip-worktree。
- [fact] 包内 smoke 在副本上执行，原始交付包保持可校验。
- [fact] 新增依赖审批基线 `docs/DEPENDENCY-POLICY.md`。
- [fact] 新增发布门检查表与验收报告模板。
- [fact] 独立审查最终复验 P0=0、P1=0。

## 3. 关键数字

- 统一演示门：21 个命令退出码全部为 0。
- Python 单测：53 passed / 3 skipped；跳过项为 Windows 无 symlink 创建权限。
- `govulncheck`：代码受影响漏洞为 0。
- 最终开发包：17 个文件，manifest 校验通过。
- manifest SHA-256：`75fbf5f0b7adf75d45030bbc2be15fedcebbd482d99d3b550227804d3fccce6f`。
- 跨 Session 交付 handoff：`ho_e456e9481f2d`，目标 `user-global`，状态 pending。

## 4. 两个后续阶段明确延后

| 阶段 | 状态 | 延后原因 | 重新启动条件 |
|---|---|---|---|
| **M4-4 容量与性能记录** | **deferred** | 用户决定等待真实业务场景/复赛数据，不以合成数据补写容量结论 | 真实数据集、查询集与 2 vCPU/4GB 或目标环境可用 |
| **M5 规模演进与 SaaS 缝隙** | **deferred** | 当前无触顶证据，提前引入 Postgres/对象存储/消息队列/ANN/SSO/ACL 会增加运维面 | M4 真实指标触顶或业务明确提出规模化需求，并完成独立里程碑评审 |

> [decision] M4-4 与 M5 都不是当前交付阶段的前置条件；下一阶段直接进入交付侧演示/验收物构建。

## 5. 生产门边界

M4-5 只关闭**内部演示门**，生产门仍 `blocked`：

- [open] M4-4 真实容量/成本报告；
- [open] 生产证书签发、轮换、吊销与秘密管理生命周期；
- [open] 干净提交上的 CI 发布候选；
- [open] 生产安全复核与例外审批；
- [open] 生产部署、升级、备份恢复与回滚 runbook 验收；
- [open] 明确的生产 SLO 决策。

manifest 校验是清单/内容自洽性检查，不是密码学签名；若需抗篡改，应在生产发布前增加签名或带外可信摘要。

## 6. 下一阶段

交付侧基于现有 `delivery/` 资产推进：

1. 演示语料包；
2. 验收报告；
3. 安装、升级、备份恢复与回滚手册；
4. 干净提交上的 CI 发布候选；
5. 交付文档与已知边界章节。

契约或行为变更必须先回架构 session 评审。

## 7. 产物索引

- 最新恢复入口：`HANDOFF-M4-5-CLOSEOUT.md`
- M4-5 实施报告：`docs/M4-5-IMPLEMENTATION-REPORT.md`
- 发布门：`delivery/RELEASE-GATE.md`
- 验收模板：`delivery/ACCEPTANCE-REPORT.template.md`
- 依赖基线：`docs/DEPENDENCY-POLICY.md`
- 统一门禁报告：`var/release-gate-report.json`
- 供应链证据：`var/release-evidence/`
- 最终开发包：`dist/qaq-delivery-dev-20261206T070117Z/`
- 交付侧入口：`HANDOFF-DELIVERY.md`

## 8. 审计与 Git 状态

- HEAD：`2f453d1`。
- M3-5/M3-6/M4-1/M4-2a/M4-2b/M4-3/M4-5 改动仍在工作树。
- 未 commit、未 push；提交与发布需用户明确授权。
- 不修改 `qaq-agent/` 生产代码、历史结果或其他 session 文档。
