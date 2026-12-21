---
name: minigo-stdlib
description: 移植或更新 Mini-Go 标准库的上游 Go 源码、补丁、API 快照、本地适配及 console 等宿主能力时使用。
---

# 选择改动位置

先对照[参考 API 与包策略](../../../cmd/mini-go-dev/core_api.go)、[公开语义](../../../USAGE.md#标准库)和所选 Go 工具链。用同一最小输入定位差异，优先修复 Mini-Go 的类型、执行或适配问题。

- 通用逻辑优先使用 Go 源码。[输出清单](../../../stdlib/upstream/files.sha256)列出的文件由[同步器](../../../cmd/mini-go-dev/stdlib_sync.go)管理。更新来源时核对文件选择、摘要、通用及无汇编变体、小端布局、JSON v1、Unicode 数据与许可。
- VM 专用实现与扩展放在同包本地 `.mgo`，上游文件内必需的修改收敛到[补丁](../../../stdlib/upstream/mini-go.patch)。保留版权、公开签名、错误语义与现有扩展。核对内置文件对 goimpl 的导入权限。
- 宿主能力在 [stdlib](../../../stdlib/) 声明，由 [host](../../../stdlib/host/) 装配。区分纯计算与 I/O，验证 console 等能力注入、缺省和拒绝路径。涉及契约时核对 [MRPC 绑定](../minigo-rpc/SKILL.md)。

在仓库根按[同步步骤](../../../DEVELOPMENT.md#标准库同步)操作。仅改本地适配时保留受管文件和快照。更新补丁要重新同步，参考版本或包范围变化才重建快照。审阅清单、许可证和 API 差异。

保留上游对原样算法的验证。同包 `*_test.mgo` 聚焦适配与扩展，Go 测试负责宿主和跨层行为。重新生成受影响的派生物与公开参考，再按[验证矩阵](../../../DEVELOPMENT.md#日常工作流)检查消费者。
