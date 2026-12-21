# 架构

[根包](./)提供 Go 嵌入入口，[cmd](cmd/)提供命令行。两者复用编译器和运行时。
包依赖由[边界检查](scripts/check-boundaries.sh)约束，构建与验证见[开发指南](DEVELOPMENT.md)。

## 从源码到执行镜像

```text
工作区快照 → 解析与类型检查 → 泛型特化和优化 → 包编译 → 入口链接 → ExecutionImage
                                                             + 可选 ProgramSymbols
```

- CLI、LSP、DAP 和嵌入入口共用 [workspace](compiler/workspace/) 的源码定位规则。[stdlib](stdlib/) 提供只读源码与[能力声明](stdlib/capability.go)。
- [compiler](compiler/) 按输入快照缓存分析、代码和符号。类型语义归 [compiler/types](compiler/types/)，镜像和符号契约归 [runtime/bytecode](runtime/bytecode/)。
- [Go](runtime/)、[Rust](playground/runtime-rust/README.md) 和 [TypeScript](playground/runtime-typescript/README.md) 各自加载[执行镜像](USAGE.md#导出执行镜像)。独立符号通过 `program_hash` 与镜像匹配。

## 执行状态与生命周期

| 对象 | 持有的状态 |
| --- | --- |
| Engine / 编译会话 | 源码注册、配置与增量输入 |
| Program | 可共享的不可变代码、类型元数据、执行计划与符号 |
| Instance | 全局变量、模块初始化、代码版本、调度器、限额与 FFI 会话 |
| Execution / scope | 一次入口及其派生任务、定时器、宿主调用与累计费用 |
| Task | 帧、局部值、defer 与等待状态 |

入口返回时交付结果快照。命名入口的派生任务可继续运行至 scope 结束，`main` 返回会停止实例内其余任务。
[实例关闭](USAGE.md#加载与关闭)停止准入、取消活动 scope 并等待清理。共享的 Host、Executor 和连接由创建方最后关闭。

[热更新](USAGE.md#热更新)在安全点切换实例代码，已有执行继续使用原版本。
同标识、同类型的全局变量复用存储，旧代码按引用回收。[服务替换](RPC.md#服务替换与关闭)由路由层单独处理。

## FFI 与 RPC

VM 通过 [ffi.Bridge](ffi/ffi.go) 调用宿主。每个实例拥有独立会话，异步结果经所属实例的事件队列交付。
[标准库宿主](stdlib/host/)装配内置服务。[MRPC 生成器](tooling/mrpc/gen/)从独立的 `.mrpc` 契约生成各端绑定，
其中 `.mgo` 与应用源码一起编译。

- [Host](rpc/host.go) 接入 FFI，管理会话准入与共享预算。[RouteSet](rpc/route_set.go) 管理方法、服务租约、资源引用与待决结果。
- [Endpoint](rpc/endpoint.go) 管理连接、分片、流量控制和远端租约。
- [Router](rpc/router/) 选择服务实例并映射资源引用。[Gateway](rpc/gateway/) 管理服务发布与连接准入。

调用、结果交付和连接排空见 [RPC 指南](RPC.md)。执行环境与权限边界见[宿主能力](USAGE.md#宿主能力)。
