# QAQ 发布门

> generated_at：2026-12-06
> 当前口径：**本地内部演示门已验证；生产门阻塞**。

## 1. 两道门

### 1.1 内部演示门

用于证明当前提交可以重复构建、通过 correctness/运维门禁，并生成可校验的单机交付包。

```bash
python scripts/release_gate.py --dry-run
python scripts/release_gate.py --version dev
# 干净工作树上的发布候选：
python scripts/release_gate.py --require-clean --version <commit-sha>
```

已有 Make 的环境也可以：

```bash
make release-check RELEASE_ARGS=--require-clean PACKAGE_VERSION="<commit-sha>"
```

演示门检查项：

- [x] Protobuf/OpenAPI/JSON Schema 生成一致；
- [x] build/vet/test/parity 通过；
- [x] 三进程 smoke 与真实临时证书 mTLS smoke 通过；
- [x] Plugin Node 单测与真实三进程 `v1`/`auto`/`legacy` 冒烟通过；
- [x] migration drill 与 backup restore drill 通过；
- [x] race 与 static/contract/module/vuln audit 通过；
- [x] 交付包校验单测通过；
- [x] 四二进制包构建并通过 manifest/SHA-256 自洽性校验；
- [x] 包内 `scripts/smoke.sh` 实际运行通过；
- [x] `var/release-gate-report.json` 与 `var/release-evidence/` 已归档。

> manifest 校验不是防篡改签名；它验证“清单与包内容一致”，不覆盖 manifest 与内容同时被替换的场景。

### 1.2 生产门

生产门在当前阶段**不得关闭**，至少还缺：

- [ ] M4-4 真实业务场景/复赛数据下的容量与成本报告；
- [ ] 生产证书签发、轮换、吊销与秘密管理生命周期；
- [ ] 干净提交上的 CI 发布候选与归档证据；
- [ ] 生产安全复核与例外审批；
- [ ] 生产部署、升级、备份恢复与回滚 runbook 验收；
- [ ] 明确的生产 SLO 决策。

演示门通过不等于生产就绪。

## 2. 证据位置

- 报告：`var/release-gate-report.json`
- 命令日志与供应链证据：`var/release-evidence/`
- 交付包：`dist/qaq-delivery-<version>-<timestamp>/`
- 包清单：`dist/qaq-delivery-<version>-<timestamp>/MANIFEST.json`

单独校验交付包：

```bash
python delivery/scripts/package.py --verify dist/qaq-delivery-<version>-<timestamp>
```
