# 共享测试数据

这里保存多端共用的输入与预期。单包数据留在所属包，跨组件测试见 [integrations](../integrations/)。
修改输入后，先核对预期结果和断点行号，再按[开发指南](../DEVELOPMENT.md#生成与派生物)更新派生物。

## 执行与字节码

| 目录 | 手写输入 | 派生物 |
| --- | --- | --- |
| [syntax](syntax/) | 解析、恢复、格式化、fuzz 与 [Go 差分语料](syntax/oracle/README.md)，其中 [vm](syntax/oracle/vm/) 也是执行镜像的源码 | — |
| [runtime](runtime/) | 源码、[执行预期](runtime/execution_expected.json)、字节码、内存与步数用例 | 执行和标准库镜像、状态观察值 `state.json`、字节码样本 `wire.json` |
| [asm](asm/source/main.mgo) | [库指令](asm/source/ops/ops.mgo)与标准指令混合查询、泛型封装、数组指针和重叠存储 | 三端绑定及 O0、O1、O2 镜像 |
| [debug](debug/) | 源码与[断点预期](debug/breakpoint.json) | 镜像、替换镜像、符号与源码映射 |

## RPC 与宿主

[契约](rpc/schema/)生成[各端绑定](rpc/generated/)，与[服务源码](rpc/source/)一起编译为[镜像](rpc/images/)。
[协议预期](rpc/wire/)和[交互场景](rpc/scenarios/)由人工维护。[TLS 凭据](rpc/tls/)仅用于本地测试。

[RPC 清单](rpc/manifest.json)和[标准库宿主清单](stdlib-host/manifest.json)记录协议、来源与文件摘要。
