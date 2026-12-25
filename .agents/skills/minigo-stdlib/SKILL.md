---
name: minigo-stdlib
description: 移植或更新 Mini-Go 标准库的上游源码、补丁和 API 快照，处理标准包适配与宿主能力装配。
---

# 选择改动位置

对照[包策略](../../../cmd/mini-go-dev/core_api.go)与[公开语义](../../../USAGE.md#标准库)，用相同输入区分语言、VM 与标准包差异。

- [上游清单](../../../stdlib/upstream/files.sha256)中的源码由[同步器](../../../cmd/mini-go-dev/stdlib_sync.go)管理。必要改动归入[补丁](../../../stdlib/upstream/mini-go.patch)，VM 适配与扩展放在同包本地 `.mgo`。
- 宿主能力在 [stdlib](../../../stdlib/capability.go) 声明，由 [host](../../../stdlib/host/) 装配。区分必需能力和可选服务，核对 goimpl 权限、注入和[回退契约](../minigo-rpc/SKILL.md)。
- [标准指令](../../../stdlib/src/vm/asm/ops/)声明变化时[重新生成绑定](../../../DEVELOPMENT.md#生成与派生物)，用同一输入比较指令和源码回退的结果。运行时差异见 [VM](../minigo-vm/SKILL.md)。
- 用同包 `*_test.mgo` 验证适配与扩展，用 Go 测试验证宿主和跨层行为。

## 同步上游

同步与采集快照时，将 `GOTOOLCHAIN` 设为 [core_api.go](../../../cmd/mini-go-dev/core_api.go) 的 `goVersion`。

- 来源或补丁变化时运行 `go run ./cmd/mini-go-dev stdlib-sync`，核对平台变体、摘要和许可。
- API 范围或格式变化时运行 `GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`，审阅签名差异。

切回[宿主工具链](../../../.go-version)运行 `go run ./cmd/mini-go-dev core-api verify`。
