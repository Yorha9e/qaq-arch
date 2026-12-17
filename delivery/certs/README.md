# 证书占位说明

本目录只放证书路径与说明，不提交私钥。

- 开发模式可使用 `insecure_dev`，仅限 dev + loopback；
- `local_cert` 仅用于本机测试；
- staging / production 强制 `mtls`；
- 生产证书签发、轮换、吊销与秘密管理尚未实现，见 `docs/PRODUCTION-CERTIFICATE-BOUNDARY.md`。
