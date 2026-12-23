---
name: minigo-stdlib
description: 移植或更新 Mini-Go 标准库的上游 Go 源码、补丁、API 快照、本地适配及 console 等宿主能力时使用。
---

# 选择改动位置

对照[包策略](../../../cmd/mini-go-dev/core_api.go)与[公开语义](../../../USAGE.md#标准库)，用相同输入比较上游和 Mini-Go，定位编译器、VM 或适配差异。

- 通用逻辑优先使用上游代码。[清单](../../../stdlib/upstream/files.sha256)中的文件由[同步器](../../../cmd/mini-go-dev/stdlib_sync.go)管理。必要改动归入[补丁](../../../stdlib/upstream/mini-go.patch)，VM 适配与扩展放在同包本地 `.mgo`。
- 宿主能力在 [stdlib](../../../stdlib/) 声明，由 [host](../../../stdlib/host/) 装配。核对 goimpl 权限、[MRPC 绑定](../minigo-rpc/SKILL.md)和能力注入。
- 同包 `*_test.mgo` 覆盖适配与扩展，Go 测试覆盖宿主和跨层行为。原样算法沿用上游验证。

## 同步上游

以下命令使用 [core_api.go](../../../cmd/mini-go-dev/core_api.go) 的 `goVersion` 作为 `GOTOOLCHAIN`。

- 来源或补丁变化时运行 `go run ./cmd/mini-go-dev stdlib-sync`，核对文件选择、平台变体、摘要和许可。
- API 范围或格式变化时运行 `GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`，审阅签名差异。

回到[宿主工具链](../../../.go-version)运行 `go run ./cmd/mini-go-dev core-api verify`。
