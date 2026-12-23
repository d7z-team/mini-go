# 共享测试数据

这里保存多端共用的输入与预期。单包数据留在所属包，跨组件测试见 [integrations](../integrations/)。
修改输入后按[开发指南](../DEVELOPMENT.md#生成与派生物)更新派生物。

## 执行与字节码

| 目录 | 手写输入 | 派生物 |
| --- | --- | --- |
| [syntax](syntax/) | 解析、恢复、格式化、fuzz 与 [Go 差分语料](syntax/oracle/README.md)，其中 [vm](syntax/oracle/vm/) 也是执行镜像的源码 | — |
| [runtime](runtime/) | 源码、[执行预期](runtime/execution_expected.json)、字节码、内存与步数用例 | 执行和标准库镜像、状态观察值 `state.json`、字节码样本 `wire.json` |
| [debug](debug/) | 源码与断点预期 | 镜像、补丁、符号与源码映射 |

[实例时钟用例](runtime/source/instance_clock/main.mgo)在模块初始化时读取时间。默认起点为 Unix 纪元，
结果为 42。三端用同一程序验证提前授时和跨调用的时钟连续性。

## RPC 与宿主

[契约](rpc/schema/)生成[各端绑定](rpc/generated/)，与[服务源码](rpc/source/)一起编译为[镜像](rpc/images/)。
[协议预期](rpc/wire/)和[交互场景](rpc/scenarios/)由人工维护。[TLS 凭据](rpc/tls/)仅用于本地测试。

[RPC 清单](rpc/manifest.json)和[标准库宿主清单](stdlib-host/manifest.json)记录协议、来源与文件摘要。
