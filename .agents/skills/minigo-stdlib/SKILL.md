---
name: minigo-stdlib
description: 同步 Mini-Go 标准库的上游源码、补丁与 API 快照，处理标准包移植、VM 适配和宿主能力装配。
---

# 选择改动位置

对照[包策略](../../../cmd/mini-go-dev/core_api.go)与[公开语义](../../../USAGE.md#标准库)，用相同输入区分语言、VM 与标准包差异。

- [同步清单](../../../stdlib/upstream/files.sha256)内的改动归入[上游补丁](../../../stdlib/upstream/mini-go.patch)，本地扩展放在同包 `.mgo`。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)核对平台变体、摘要、许可与 API。
- 区分包的必需能力与[可选服务](../../../stdlib/capability.go)。宿主装配查 [host](../../../stdlib/host/)，绑定与回退查 [MRPC](../minigo-rpc/SKILL.md)。
- 同包 `*_test.mgo` 验证适配，Go 测试验证宿主行为。[标准指令](../../../stdlib/src/vm/asm/ops/)与源码回退用同一输入对照。公开声明和注释同步检查[参考页](../../../docs/reference/README.md)。
