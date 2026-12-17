# M4-5 实施报告：发布与供应链加固

> generated_at：2026-12-06
> status：**implemented / internal_demo_gate_verified**
> 范围：统一演示门、CI action pin、供应链证据、依赖审批基线、四二进制交付包构建/校验/包内 smoke。
> 不在本轮范围：M4-4 真实容量数据、生产证书生命周期、生产门关闭、M5 规模演进。

## 1. 目标与状态口径

- [fact] M4-5 值得做：它把“可运行”补成“可重复构建、可校验、可交付”，且不依赖 M4-4 合成容量压测。
- [decision] 本轮只关闭**内部演示/发布候选门**；生产门继续阻塞于真实容量数据与生产证书生命周期。
- [fact] 本地统一演示门已通过；干净提交上的 CI 发布候选仍需后续 commit/CI 运行确认。
- [fact] 当前不是生产就绪；未自动 commit/push。

## 2. 交付包构建与校验

### 2.1 构建

- 四二进制：`qaqd`、`qaq-worker`、`qaq-index`、`qaqctl`。
- 固定 Go `1.26.11`；构建参数：`-trimpath -buildvcs=false -ldflags=-s -w -buildid=`。
- 后缀由 `go env GOOS` 决定；manifest 记录 `GOOS/GOARCH/CGO_ENABLED/GOFLAGS`。
- 支持 `SOURCE_DATE_EPOCH`；CI 从 commit committer timestamp 注入。
- `--require-clean` 同时检查普通 dirty、assume-unchanged 与 skip-worktree。
- manifest 记录 `source_commit`、`source_tree`、`source_dirty`、构建参数与文件 SHA-256。

### 2.2 校验

- 校验 manifest schema、四二进制、文件清单、size/SHA-256。
- 拒绝缺失/额外文件、路径穿越、绝对路径、反斜杠、Windows ADS、symlink/reparse point、重复条目与大小/哈希篡改。
- 校验是**清单与包内容的自洽性检查**，不是密码学签名；不覆盖 manifest 与内容同时被替换的场景。

### 2.3 包内 smoke

- 统一门禁在 `var/package-smoke-run/` 的交付包副本上运行 `scripts/smoke.sh`。
- smoke 覆盖三进程 health、`qaqctl doctor`、config/Profile/SQLite/qaq-ops/TCP 检查。
- 副本无论成功失败都清理，原始交付包保持可校验。

## 3. 统一演示门与证据

`scripts/release_gate.py` 顺序执行：

```text
tools → generate-check → check → test → parity → smoke → smoke-mtls
→ migration-drill → backup-restore-drill → race → audit → package-test
→ package-build → package-verify → package-smoke
```

证据：

- `var/release-gate-report.json`：命令、退出码、耗时、Git/Go/Python/平台、包路径与 manifest SHA-256；
- `var/release-evidence/commands/`：逐命令日志；
- `var/release-evidence/go-modules.json`、`tools.versions.env`、`tools.lock`、`audit.log`；
- CI 上传整个 `var/` 与交付包，保留 14 天。

## 4. CI 与供应链

- CI action 固定完整 SHA：
  - checkout `11d5960a326750d5838078e36cf38b85af677262`（v4.4.0）
  - setup-go `40f1582b2485089dde7abd97c1529aa768e1baff`（v5.6.0）
  - setup-python `a26af69be951a213d495a4c3e4e4022e16d87065`（v5.6.0）
  - upload-artifact `ea165f8d65b6e75b540449e92b4886f43607fa02`（v4.6.2）
- CI 使用 `make release-check RELEASE_ARGS=--require-clean`，超时 60 分钟，同 ref 取消旧运行。
- 静态审计改为校验统一门禁契约与 CI SHA pin，不再依赖旧 CI 命令字面量。
- 新依赖审批规则与存量直接依赖基线见 `docs/DEPENDENCY-POLICY.md`。

## 5. 验证结果

- [fact] Python 单测：53 passed / 3 skipped；跳过项为 Windows 无 symlink 创建权限，已有 mock 分支覆盖。
- [fact] `python scripts/audit_static.py`：通过。
- [fact] 统一演示门：通过；全部 21 个命令退出码为 0。
- [fact] `govulncheck`：代码受影响漏洞为 0。
- [fact] 最终交付包：`dist/qaq-delivery-dev-20261206T070117Z/`。
- [fact] manifest SHA-256：`75fbf5f0b7adf75d45030bbc2be15fedcebbd482d99d3b550227804d3fccce6f`。
- [fact] 包内 smoke：通过；事后 `--verify` 仍通过（17 files）。
- [fact] 独立审查最终复验：P0=0、P1=0。

## 6. 纠正记录

| 旧结论/实现 | 新证据 | 新结论 | 影响 |
|---|---|---|---|
| CI 保留旧 `make <target>` 字面量即可 | 统一门禁改为单入口后静态审计必红 | 静态审计改为校验 release gate 契约与 SHA pin | P0 关闭 |
| Windows Python 可直接调用 `bash script` | 非登录 Git Bash 拿到 Windows 分号 PATH，smoke 找不到 Go | Windows 改用 Git Bash `-lc` | 仓库 smoke 恢复 |
| 打包参数可独立传 `-buildid=` | `go build` 报 flag 未定义 | 合并进 `-ldflags=-s -w -buildid=` | 打包恢复 |
| 可直接在交付包上跑 smoke | smoke 生成 var/logs 未登记文件 | 在副本上 smoke 并清理 | 交付包保持可校验 |
| lowercase 标记足以覆盖隐藏改动 | `skip-worktree` 使用 `S` 前缀 | lowercase 与 `S` 都视为 dirty | `--require-clean` 绕过关闭 |

## 7. 未决项与边界

- [open] M4-4 真实容量/成本数据：`deferred`，等待真实业务场景/复赛数据。
- [open] 生产证书签发、轮换、吊销与秘密管理：未实现。
- [open] 干净提交上的 CI 发布候选：当前工作树未提交，本地门禁使用 dirty 开发包；CI `--require-clean` 路径已在契约中固定。
- [open] 是否需要 manifest 签名/带外可信摘要：当前仅自洽校验，生产发布前再决策。
- [fact] 剩余 P2 为字节级复现、TOCTOU、单命令超时、证据命名等非阻断项，未在本轮扩大范围。

## 8. 下一阶段

1. 交付侧基于 `delivery/` 与发布候选包构建演示语料、验收报告和安装/升级/回滚手册。
2. 用户明确后再 commit/push，并在干净提交上跑 CI 发布候选。
3. 真实业务数据到位后补 M4-4，再评估生产门与 M5。
