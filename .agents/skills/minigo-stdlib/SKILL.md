---
name: minigo-stdlib
description: 同步 Mini-Go 标准库的上游源码、补丁与 API 快照，处理标准包移植、VM 适配和宿主能力装配。
---

# 选择改动位置

对照[包策略](../../../cmd/mini-go-dev/core_api.go)与[公开语义](../../../USAGE.md#标准库)，用相同输入区分语言、VM 与标准包差异。

- [上游清单](../../../stdlib/upstream/files.sha256)中的源码由[同步器](../../../cmd/mini-go-dev/stdlib_sync.go)管理。必要改动归入[补丁](../../../stdlib/upstream/mini-go.patch)，本地扩展放在同包 `.mgo`。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)同步，核对平台变体、摘要、许可和 API 差异。
- 宿主能力在 [stdlib](../../../stdlib/capability.go) 声明，由 [host](../../../stdlib/host/) 装配。核对包的必需能力、可选服务、goimpl 权限和[回退契约](../minigo-rpc/SKILL.md)。
- 用同包 `*_test.mgo` 验证适配，用 Go 测试验证宿主行为。[标准指令](../../../stdlib/src/vm/asm/ops/)与源码回退使用相同输入对照。
