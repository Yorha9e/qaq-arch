# QAQ 可运行包构建报告

> **generated_at**：2026-12-06T06:04:22Z  
> **updated_at**：2026-12-06T07:49:28Z  
> **status**：`m4_5_internal_demo_gate_verified / package_verified`  
> **package**：`dist/qaq-delivery-dev-20261206T070117Z/`

## 1. 构建结果

- Go：`go1.26.12 windows/amd64`
- 四二进制：
  - `bin/qaqd.exe`
  - `bin/qaq-worker.exe`
  - `bin/qaq-index.exe`
  - `bin/qaqctl.exe`
- 配置文件、Policy Profile、Knowledge Profile、告警样例、证书占位已打包；
- `MANIFEST.json` 记录源提交、dirty 状态、文件哈希与已知边界。

## 2. Smoke 结果

执行：

```bash
bash scripts/smoke.sh
```

结果：

- qaqd health：200；
- qaq-worker health：200；
- qaq-index health：200；
- `qaqctl doctor`：ok=true；
- config / knowledge_profile / sqlite_ro / qaq_ops_chain / worker_tcp / index_tcp 全部通过；
- 进程已正常停止。

## 3. 交付状态

- [x] 四二进制构建；
- [x] 单机配置与 Profile；
- [x] 启动 / 停止 / 健康检查；
- [x] 一键 smoke；
- [x] MANIFEST 与已知边界；
- [x] M4-5 内部演示门与包校验；
- [x] 验收报告模板；
- [ ] systemd / Windows service；
- [ ] 演示语料包；
- [ ] 安装 / 升级 / 回滚手册。

## 4. 边界

- `internal_dev_verified / not_production_ready`；
- M4-5 内部演示门已验证；
- M4-4 容量与性能记录 `deferred`，等待真实业务数据；
- 生产证书生命周期未实现；
- 生产门仍 `blocked`；
- 不宣称生产就绪。
