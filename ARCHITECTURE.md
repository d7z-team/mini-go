# 架构

[根包](./)提供 Go 嵌入入口，[cmd](cmd/)提供命令行。两者复用编译器和运行时。
包依赖由[边界检查](scripts/check-boundaries.sh)约束，构建与验证见[开发指南](DEVELOPMENT.md)。

## 从源码到执行镜像

- CLI、LSP、DAP 和嵌入入口通过 [workspace](compiler/workspace/) 定位源码。[stdlib](stdlib/) 提供内置源码和[宿主能力声明](stdlib/capability.go)。
- [compiler](compiler/) 按输入快照检查类型、优化、编译并链接入口。类型语义归 [compiler/types](compiler/types/)，镜像和调试符号契约归 [runtime/bytecode](runtime/bytecode/)。
- [Go](runtime/)、[Rust](playground/runtime-rust/README.md) 和 [TypeScript](playground/runtime-typescript/README.md) 加载同一格式的[执行镜像](USAGE.md#导出执行镜像)。独立符号通过 `program_hash` 匹配镜像。

## 编辑与调试

- [compiler/language](compiler/language/) 从源码快照提供诊断、导航和编辑。[compiler/service](compiler/service/) 提供嵌入式会话，[tooling/lsp](tooling/lsp/) 处理协议和文档同步。契约缓冲区独立于 Mini-Go 导入图，解析与校验复用 [tooling/mrpc](tooling/mrpc/)。
- [tooling/dap](tooling/dap/) 将断点、单步和变量请求映射到运行时的暂停状态。[CLI](cmd/mini-go/) 负责加载项目，[VS Code 扩展](vscode-ext/README.md) 管理各工作区的客户端、命令和调试配置。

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
[MRPC 生成器](tooling/mrpc/gen/)从独立的 `.mrpc` 契约生成各端绑定，`.mgo` 绑定与应用源码一起编译。

[extension.Set](extension/extension.go) 提供编译源码和宿主服务工厂。[stdlib/host](stdlib/host/) 按[宿主配置](USAGE.md#宿主能力)装配和关闭 provider。

[rpc.Host](rpc/host.go) 管理会话和共享预算，[RouteSet](rpc/route_set.go) 持有绑定、资源引用与待决结果。跨进程时，[Endpoint](rpc/endpoint.go) 负责传输和流量控制，[Router](rpc/router/) 选择实例并映射资源，[Gateway](rpc/gateway/) 管理发布与准入。调用与关闭流程见 [RPC 指南](RPC.md)。
