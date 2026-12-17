# QAQ 验收报告

> generated_at：<timestamp>
> status：<passed|failed|blocked>
> package：<path>
> manifest_sha256：<sha256>

## 1. 环境

- OS / arch：
- Go：
- Python：
- 源提交：
- 工作树是否干净：
- 部署模式：

## 2. 构建与供应链

- [ ] 四二进制构建成功；
- [ ] `MANIFEST.json` 校验通过；
- [ ] `go mod tidy -diff` / `go mod verify` 通过；
- [ ] `govulncheck` critical/high 为 0；
- [ ] CI action 与工具版本 pin 已核对。

## 3. 功能与隔离

- [ ] ingest → search → fetch → resolve；
- [ ] 异步 job 与幂等重试；
- [ ] tenant/project/scope 隔离；
- [ ] 默认 `/v1/retrieve` golden 不变；
- [ ] Knowledge Profile 默认 identity 与显式 Profile 投影。

## 4. 运维与故障

- [ ] health/ready/metrics/pprof；
- [ ] admin 401/403 与跨租户负例；
- [ ] config/snapshot reload 与 rollback；
- [ ] migration drill；
- [ ] backup restore drill；
- [ ] 事件链与 active snapshot 一致性。

## 5. 已知边界

- M4-4 真实容量数据：
- 生产证书生命周期：
- 其他未关闭项：

## 6. 结论

- 演示门：<passed|failed>
- 生产门：<blocked|passed>
- 是否允许交付：<yes|no>
- 审批人 / 日期：
