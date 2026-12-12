# Mini-Go 标准库

本目录保存与引擎版本配套的标准库源码、能力声明和可选 Go 宿主实现。公开包和 API 以
[生成参考](../docs/reference/README.md)为准，宿主能力的装配方式见[使用指南](../USAGE.md#宿主能力)。

## 目录职责

| 路径 | 职责 |
| --- | --- |
| `src/<import-path>/` | Go 1.27.5 通用源码、VM 适配和 Mini-Go 扩展 |
| [src/goimpl](src/goimpl/) | 内置标准库专用的辅助包和平台声明 |
| [upstream](upstream/) | 上游文件选择、SHA-256 摘要和本地补丁 |
| [host/](host/) | 控制台、环境和文件系统的契约、绑定、provider、后端与宿主装配 |
| [stdlib.go](stdlib.go)、[capability.go](capability.go) | `stdlib.Open()` 只读源码树与可选能力声明 |

[输出清单](upstream/files.sha256)中的源码由[同步命令](../DEVELOPMENT.md#外部参考)生成。
VM 适配与扩展放在同包的本地文件中，例如 [math 的浮点位转换](src/math/floatbits.mgo)。
同目录 `*_test.mgo` 覆盖本地适配和扩展，Go 测试负责宿主与跨层行为。
运行时的实际行为见[标准库使用说明](../USAGE.md#标准库)。

移植源码保留原版权头，适用 [Go 许可证](LICENSE_GO)。
