# 架构

[Go 嵌入入口](engine.go)与 [CLI](cmd/mini-go/) 共用编译器和运行时。组件依赖见[边界检查](scripts/check-boundaries.sh)。

## 从源码到执行镜像

- [workspace](compiler/workspace/) 为编译和编辑提供一致的源码与嵌入资源快照。[编译器](compiler/)将选中的包编译为线性寄存器字节码。
- [types](compiler/types/) 定义类型关系。[bytecode](runtime/bytecode/) 定义包、执行镜像和独立调试符号。[链接器](compiler/linker_image.go)从已验证的包组装镜像，符号通过 `program_hash` 匹配镜像。
- [Go](runtime/)、[Rust](playground/runtime-rust/README.md) 和 [TypeScript](playground/runtime-typescript/README.md) 加载同一[镜像](USAGE.md#导出执行镜像)，共享指令语义和[逻辑费用](runtime/bytecode/storage_cost.go)。执行计划和物理存储布局由各端决定。
- [extension.Set](extension/extension.go) 装配源码、[库指令](USAGE.md#依赖库指令)和宿主服务。[标准指令](stdlib/src/vm/asm/ops/)与第三方指令都由定义包声明，镜像记录契约，宿主提供实现。

## 编辑与调试

[VS Code 扩展](vscode-ext/README.md)选择项目，CLI 装配源码和[磁盘位置索引](compiler/workspace/source_locations.go)。
[language](compiler/language/) 管理文档版本和语义快照，[service](compiler/service/) 提供嵌入式会话。
[LSP](tooling/lsp/) 将编辑器请求映射到文档，[DAP](tooling/dap/) 按编译时源码定位断点和栈帧。

## 执行状态与生命周期

| 对象 | 持有的状态 |
| --- | --- |
| Engine / 编译会话 | 源码、构建配置和增量输入 |
| Program | 可共享的代码、类型元数据、执行计划与符号 |
| Instance | 全局变量、代码版本、时钟、调度器、限额与 FFI 会话 |
| Execution | 一次入口调用及其结果快照 |
| scope | 入口及其派生任务、定时器与宿主调用 |
| Task | 帧、局部值、defer 与等待状态 |

命名入口返回后，派生任务可继续运行至 scope 结束。Go 的 [main 入口](USAGE.md#program-与-instance)结束时关闭实例。
[实例关闭](USAGE.md#加载与关闭)会取消活动 scope 并等待清理。共享的 Host、Executor 和连接由创建方关闭。

[热更新](USAGE.md#热更新)在安全点切换代码，已有执行持有原版本，旧代码按引用回收。[服务替换](RPC.md#服务替换与关闭)归路由层管理。

## FFI 与 RPC

- [stdlib](stdlib/capability.go) 声明宿主能力，[stdlib/host](stdlib/host/) 按[配置](USAGE.md#宿主能力)装配并关闭服务。VM 通过 [ffi.Bridge](ffi/ffi.go) 打开实例专属会话，异步结果经实例事件队列交付。
- 编辑器和[绑定生成器](tooling/mrpc/gen/) 共用 [MRPC](tooling/mrpc/) 契约解析与校验。生成的 `.mgo` 绑定与应用一起编译。
- [rpc.Host](rpc/host.go) 管理会话和共享预算，[RouteSet](rpc/route_set.go) 持有绑定、资源引用与待决结果。[交付方式](RPC.md#调用期限错误与资源)由方法的结果类型决定。
- [Endpoint](rpc/endpoint.go) 负责传输和流量控制，[Router](rpc/router/) 选择实例并映射资源，[Gateway](rpc/gateway/) 管理发布与准入。
