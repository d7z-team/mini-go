---
name: minigo-stdlib
description: 移植或更新 Mini-Go 标准库的上游 Go 源码、补丁、API 快照、本地适配及 console 等宿主能力时使用。
---

# 选择改动位置

对照[包策略](../../../cmd/mini-go-dev/core_api.go)与[公开语义](../../../USAGE.md#标准库)，用相同输入比较上游和 Mini-Go，先定位类型、运行时或适配差异。

- 通用逻辑优先使用 Go 源码。[清单](../../../stdlib/upstream/files.sha256)中的文件由[同步器](../../../cmd/mini-go-dev/stdlib_sync.go)管理。必要的源码改动收敛到[补丁](../../../stdlib/upstream/mini-go.patch)，VM 适配与扩展放在同包本地 `.mgo`。
- 宿主能力在 [stdlib](../../../stdlib/) 声明，由 [host](../../../stdlib/host/) 装配。检查 goimpl 导入权限、[MRPC 绑定](../minigo-rpc/SKILL.md)和能力注入、缺省及拒绝路径。
- 同包 `*_test.mgo` 覆盖适配与扩展，Go 测试覆盖宿主和跨层行为。原样算法沿用上游验证。

## 同步上游

在仓库根把 `GOTOOLCHAIN` 设为 [core_api.go](../../../cmd/mini-go-dev/core_api.go) 中的 `goVersion`，按变更选择命令。

- 来源或补丁变化时运行 `go run ./cmd/mini-go-dev stdlib-sync`。核对文件选择、通用及无汇编变体、小端布局、JSON v1、Unicode 数据、摘要与许可。
- API 范围或格式变化时运行 `GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`，审阅签名和错误语义差异。
