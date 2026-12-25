# 架构

[Go 嵌入入口](./)与 [CLI](cmd/mini-go/) 共用编译器和运行时。包依赖由[边界检查](scripts/check-boundaries.sh)约束。

## 从源码到执行镜像

- [workspace](compiler/workspace/) 将逻辑文件映射到本地路径，区分项目文档与可导入的全部源码。构建按目标和依赖选择源码与嵌入资源。
- [compiler](compiler/) 从输入快照生成执行镜像。类型语义归 [types](compiler/types/)，镜像和调试符号的格式归 [bytecode](runtime/bytecode/)。
- [extension.Set](extension/extension.go) 装配源码、[库指令](USAGE.md#依赖库指令)和宿主服务。[标准指令](stdlib/src/vm/asm/ops/)与第三方指令都由定义包声明，镜像记录契约，宿主提供实现。
- [Go](runtime/)、[Rust](playground/runtime-rust/README.md) 和 [TypeScript](playground/runtime-typescript/README.md) 加载同一格式的[镜像](USAGE.md#导出执行镜像)。独立符号通过 `program_hash` 匹配镜像。

## 编辑与调试

[VS Code 扩展](vscode-ext/README.md)选择文件所属项目，CLI 装配构建与调试共用的源码视图。
[language](compiler/language/) 维护语义快照，[service](compiler/service/) 提供嵌入式会话。
[LSP](tooling/lsp/) 跟踪编辑中的文档，[DAP](tooling/dap/) 按编译时源码定位断点和栈帧。

## 执行状态与生命周期

| 对象 | 持有的状态 |
| --- | --- |
| Engine / 编译会话 | 源码注册、配置与增量输入 |
| Program | 可共享的不可变代码、类型元数据、执行计划与符号 |
| Instance | 全局变量、模块初始化、代码版本、时钟、调度器、限额与 FFI 会话 |
| Execution / scope | 一次入口及其派生任务、定时器、宿主调用与累计费用 |
| Task | 帧、局部值、defer 与等待状态 |

入口返回时交付结果快照。命名入口和默认入口的派生任务可继续运行至 scope 结束。
通过 [`StartMain` 或 `CallMain`](runtime/instance_call.go) 启动的程序在 `main` 返回时停止实例内其余任务。
[实例关闭](USAGE.md#加载与关闭)停止准入、取消活动 scope 并等待清理。共享的 Host、Executor 和连接由创建方最后关闭。

实例按加载策略和实例策略为每个代码版本绑定指令，`asm.Has` 查询当前执行版本的可用指令。
[热更新](USAGE.md#热更新)在安全点切换实例代码，已有执行继续使用原版本。
同标识、同类型的全局变量复用存储，旧代码按引用回收。[服务替换](RPC.md#服务替换与关闭)由路由层单独处理。

## FFI 与 RPC

[stdlib](stdlib/) 声明宿主能力，[stdlib/host](stdlib/host/) 按[配置](USAGE.md#宿主能力)装配并关闭服务。

VM 通过 [ffi.Bridge](ffi/ffi.go) 打开实例专属会话，异步结果经实例事件队列交付。
[实例时钟](USAGE.md#实例时钟)在模块初始化前确定，可由会话授时一次。

编辑器和[绑定生成器](tooling/mrpc/gen/) 共用 [MRPC](tooling/mrpc/) 契约解析与校验。生成的 `.mgo` 绑定与应用一起编译。
[rpc.Host](rpc/host.go) 管理会话和共享预算，[RouteSet](rpc/route_set.go) 持有绑定、资源引用与待决结果。

跨进程时，[Endpoint](rpc/endpoint.go) 负责传输和流量控制，[Router](rpc/router/) 选择实例并映射资源，[Gateway](rpc/gateway/) 管理发布与准入。调用与关闭见 [RPC 指南](RPC.md)。
