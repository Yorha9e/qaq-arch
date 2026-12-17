# QAQ 单机可运行交付包

> status：`internal_dev_verified / not_production_ready`

本目录用于构建 QAQ 四二进制可运行包。包内包含：

- `bin/`：qaqd、qaq-worker、qaq-index、qaqctl；
- `deploy/`：配置、Policy Profile、Knowledge Profile、告警样例、证书占位；
- `scripts/`：启动、停止、健康检查与 smoke；
- `var/`、`logs/`：运行数据与日志目录；
- 运行时要求：Bash、Python 3.11+（可用 `QAQ_PYTHON` 指定解释器）；
- `MANIFEST.json`：版本、Go 版本、源提交、文件哈希与已知边界。

Plugin 源码单独位于 `qaq-arch/omkc-plugins/qaq-query/`，不在本四二进制包内；交付侧按源码打包。Dockerfile/Compose 由最小闭环基于源码提供，不在架构侧范围。

## 构建

```bash
python delivery/scripts/package.py --version dev
```

输出到 `dist/qaq-delivery-dev-<timestamp>/`。

## 启动

```bash
export QAQ_TOKENS_JSON='[{"token":"dev-token","claims":{"subject":"dev-user","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":[],"global_write":true,"all_access":false}}]'
bash scripts/start.sh
bash scripts/health.sh
bash scripts/stop.sh
```

## Smoke

```bash
bash scripts/smoke.sh
```

## 校验与发布门

在仓库根目录执行：

```bash
python delivery/scripts/package.py --verify dist/qaq-delivery-dev-<timestamp>
python scripts/release_gate.py --dry-run
python scripts/release_gate.py --version dev
```

干净工作树上的发布候选使用 `--require-clean`。统一演示门会生成 `var/release-gate-report.json` 与 `var/release-evidence/`；检查清单见 `delivery/RELEASE-GATE.md`，验收模板见 `delivery/ACCEPTANCE-REPORT.template.md`。

`MANIFEST.json` 校验用于确认包内文件与清单自洽，不提供密码学签名；若 manifest 与包内容同时被替换，需依赖带外可信摘要或签名机制。

## 边界

- 当前定位为内部开发/演示交付，不是生产就绪；
- M4-4 真实容量与性能记录仍 `deferred`；
- 生产证书生命周期未实现；
- M4-5 本地内部演示门已验证，生产门仍阻塞；
- 不宣称生产就绪。
