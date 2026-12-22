---
name: minigo-stdlib
description: 移植或更新 Mini-Go 标准库的上游 Go 源码、补丁、API 快照、本地适配及 console 等宿主能力时使用。
---

# 选择改动位置

先对照[参考 API 与包策略](../../../cmd/mini-go-dev/core_api.go)、[公开语义](../../../USAGE.md#标准库)和所选 Go 工具链。用同一最小输入定位差异，优先修复 Mini-Go 的类型、执行或适配问题。

- 通用逻辑优先使用 Go 源码。[输出清单](../../../stdlib/upstream/files.sha256)列出的文件由[同步器](../../../cmd/mini-go-dev/stdlib_sync.go)管理。更新来源时核对文件选择、摘要、通用及无汇编变体、小端布局、JSON v1、Unicode 数据与许可。
- VM 专用实现与扩展放在同包本地 `.mgo`，上游文件内必需的修改收敛到[补丁](../../../stdlib/upstream/mini-go.patch)。保留版权、公开签名、错误语义与现有扩展。核对内置文件对 goimpl 的导入权限。
- 宿主能力在 [stdlib](../../../stdlib/) 声明，由 [host](../../../stdlib/host/) 装配。区分纯计算与 I/O，验证 console 等能力注入、缺省和拒绝路径。涉及契约时核对 [MRPC 绑定](../minigo-rpc/SKILL.md)。

## 同步上游

- 调整[文件选择或补丁](../../../stdlib/upstream/)后运行 `GOTOOLCHAIN=go1.27.5 go run ./cmd/mini-go-dev stdlib-sync`，核对清单和许可证。
- 参考 API 范围或格式变化时运行 `GOTOOLCHAIN=go1.27.5 GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`，审阅 API 差异。

同包 `*_test.mgo` 聚焦适配与扩展，上游原样算法沿用 Go 的验证。Go 测试覆盖宿主和跨层行为。按[开发指南](../../../DEVELOPMENT.md#生成与派生物)更新派生物并验证消费端。
