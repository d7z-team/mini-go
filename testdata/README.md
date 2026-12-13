# 共享测试数据

本目录保存多个组件或语言共同消费的输入、预期和派生镜像。单个包专有的数据留在所属包，跨 compiler/runtime
的行为由 [integrations](../integrations/README.md) 组织。

## 目录分工

| 路径 | 内容 |
| --- | --- |
| [syntax/oracle](syntax/oracle/README.md) | 官方 Go 与 Mini-Go 共用的 `.mgo` 单文件、项目、诊断和跨 VM 语料 |
| [syntax](syntax/) | 词法与语法恢复、资源限制、格式化和 fuzz 输入 |
| [runtime](runtime/) | 执行源码、bytecode 输入、步数、内存状态、wire 和多后端镜像 |
| [rpc](rpc/) | MRPC schema、wire golden、场景、服务源码、生成绑定和 VM 镜像 |
| [stdlib-host](stdlib-host/) | 宿主标准库场景与 Go/Rust 对照镜像 |
| [debug](debug/) | 原生 Go 构建的镜像、符号、源码映射、补丁及共享断点预期 |

## 事实源与派生物

### 执行与字节码

下表的相对路径以 [runtime](runtime/) 为基准。

| 数据 | 生成与验证 |
| --- | --- |
| `source/`、[语言用例](syntax/oracle/vm/)、`execution_expected.json` | 手写源码与语义预期，供 Go、Rust、TypeScript 消费 |
| `memory_*.json`、`storage_cost.json`、`step_limits.json` | 手写执行和存储契约；各后端按契约验证 |
| `execution.json.gz`、`stdlib.json.gz` | Go 工具根据源码和预期生成的执行镜像 |
| `state.json` | Go 运行时执行最小字节码后记录的状态和内存观察值，供 Rust 与 TypeScript 对照 |
| `wire.json` | 由 Go 字节码模型生成，Rust 和 TypeScript 独立验证 |

### RPC 与宿主

[契约](rpc/schema/)、[服务源码](rpc/source/)、[协议预期](rpc/wire/)和[交互场景](rpc/scenarios/)由人工维护。
生成器从契约生成[绑定](rpc/generated/)，再将绑定与服务源码编译为[镜像](rpc/images/)。
[RPC 清单](rpc/manifest.json)和[标准库宿主清单](stdlib-host/manifest.json)记录各文件的来源、用途和摘要。
[tls](rpc/tls/) 仅提供本地测试凭据。

## 更新

修改手写源码、schema、场景或预期后，通过根 [generate.go](../generate.go) 重新生成对应的 binding、契约、
镜像和 manifest。生成顺序、补齐镜像的入口和跨语言验证矩阵统一见
[开发指南](../DEVELOPMENT.md#生成与派生物)。
