# 生产证书管理边界

> generated_at：2026-12-06
> status：boundary documented
> 适用范围：qaqd、qaq-worker、qaq-index、qaqctl 的文件式 mTLS 配置与运维流程。

## 1. 当前已实现

- `staging` / `production` 配置强制 `auth.mode = "mtls"`；`insecure_dev` 仅在 dev、loopback 且显式确认时可用。
- 三进程之间使用文件式 CA、服务证书与私钥建立 mTLS，并从证书提取 service identity。
- qaqd admin HTTP 仍绑定 loopback，独立要求 Bearer 与 `admin:read/admin:write`；admin HTTP 本身不是 mTLS listener。
- `qaqctl doctor` 检查 CA、服务证书链、EKU 与有效期。
- `scripts/smoke-mtls.sh` 使用临时 CA 与四服务证书完成真实三进程互联、admin API、CLI、审计链与 snapshot rollback smoke。
- 配置加载拒绝 URL userinfo；私钥路径可以出现在 TOML 中，但私钥内容不得进入仓库、日志、trace、metrics 或审计详情。

## 2. 当前未实现

以下能力不属于 M4-2b，不得表述为已实现：

- 私有 PKI / CA 的搭建与运营；
- 证书签发、自动续期、自动轮换与吊销列表分发；
- 秘密管理器集成（Vault、KMS、云 Secret Manager 等）；
- 运行中进程的证书热加载；
- 跨主机信任分发、证书资产 inventory 与到期告警；
- 生产证书泄漏演练、吊销演练与灾难恢复证书。

## 3. 配置 reload 与证书的关系

- `tls.*` 属于不可热更新配置段。通过 admin config reload 修改 CA、证书、私钥路径或 server name 会被拒绝，必须重启进程。
- 即使只替换证书文件内容，运行中的进程也不会重新加载；需要滚动重启。
- worker/index 与 qaqd 必须使用同一信任锚与兼容的 service identity 规则，否则失败关闭。

## 4. 生产 operator runbook

1. **确定 PKI 责任方**：明确 CA 所有者、签发流程、证书有效期、吊销联系人与应急窗口。
2. **建立资产清单**：记录 qaqd、qaq-worker、qaq-index、qaqctl 的证书主体、SAN、EKU、序列号、有效期与保管位置。
3. **签发证书**：
   - 服务证书同时包含 `serverAuth` 与 `clientAuth` EKU；
   - SAN 包含实际连接的 DNS/IP；qaqctl 使用独立客户端证书；
   - 私钥最小权限读取，建议属主限定、mode `0600`。
4. **原子部署**：将新证书与私钥作为一组文件部署到目标路径，先校验链与 EKU，再滚动重启。
5. **验证**：运行 `qaqctl doctor`、`scripts/smoke-mtls.sh` 或生产等价探针；确认 admin 401/403、跨服务调用与 qaq-ops 链正常。
6. **轮换**：在旧证书到期前完成签发、部署、滚动重启与验证；保留旧证书材料直到回滚窗口结束。
7. **吊销**：从 CA 侧吊销并更新信任/CRL 策略，随后重启或隔离受影响服务；当前项目不自动完成该流程。
8. **备份**：备份 CA 信任材料、证书清单与恢复 runbook；私钥按秘密管理策略备份，不进入普通代码仓库。

## 5. 进入生产前的退出条件

- [ ] PKI 责任方与证书有效期策略明确。
- [ ] 四服务证书的 SAN/EKU/文件权限经过审核。
- [ ] 至少完成一次轮换与回滚演练。
- [ ] 至少完成一次吊销或证书失效演练。
- [ ] 秘密存储、访问审计与到期告警有明确方案。
- [ ] 生产环境完成真实证书三进程互联与故障探针。

## 6. 失败语义

- 证书链、EKU、server name 或 service identity 不匹配：连接失败，业务请求失败关闭。
- 证书过期：doctor 失败，新连接失败；已建立连接是否继续由 TLS 栈与进程生命周期决定，不能依赖其长期有效。
- 私钥文件不可读或权限错误：进程启动或重启失败，不静默降级为 `insecure_dev`。
