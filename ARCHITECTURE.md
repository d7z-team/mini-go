# 架构

[使用指南](USAGE.md)介绍公开 API，[开发指南](DEVELOPMENT.md)说明构建与验证。依赖约束由[边界检查](scripts/check-boundaries.sh)执行。

## 组件边界

| 组件 | 职责 |
| --- | --- |
| 根包 `minigo` 与 [cmd](cmd/) | 分别提供 Go 嵌入入口与命令行，复用同一套编译和执行能力 |
| [compiler](compiler/) | 解析源码、检查类型、优化和链接。类型语义归 [compiler/types](compiler/types/) |
| [runtime/bytecode](runtime/bytecode/) | 定义编译器和各端加载器共享的[字节码契约](spec/bytecode.json) |
| [runtime](runtime/) | 加载镜像、调度任务、管理实例状态与资源限额 |
| [stdlib](stdlib/) | 提供只读源码与[能力声明](stdlib/capability.go)。[stdlib/host](stdlib/host/) 装配宿主服务 |
| [tooling](tooling/) | 基于编译器和调试接口提供语言工具，按独立的 MRPC 契约生成绑定 |

## 从源码到执行镜像

```text
源码与资源 → 工作区快照 → 解析、类型检查与泛型特化 → HIR 优化
          → 冻结包与导出数据 → 入口链接与可达性裁剪 → ExecutionImage
                                                    + 可选 ProgramSymbols
```

CLI、LSP、DAP 和嵌入入口共用 [workspace](compiler/workspace/) 的包发现与源码定位规则。
编译器按输入快照缓存分析、代码和符号。源码与独立的 `.mrpc` 契约是重建依据，生成的 `.mgo` 与普通源码一起编译。

Go、[Rust](playground/runtime-rust/README.md) 和 [TypeScript](playground/runtime-typescript/README.md)
加载器在创建 Program 前检查镜像版本、限额和能力。独立调试符号的 `program_hash` 必须匹配镜像。
可用指令由后端实现、Program 策略与实例策略共同决定。

## 执行状态与生命周期

| 对象 | 持有的状态 |
| --- | --- |
| Engine / 编译会话 | 源码注册、配置、增量输入与请求协调 |
| Program | 可共享的不可变代码、类型元数据、执行计划与符号 |
| Instance | 全局变量、模块初始化、代码版本、调度器、限额与 FFI 会话 |
| Execution / scope | 一次入口及其派生任务、定时器、宿主调用与累计费用 |
| Task | 帧、局部值、defer 与等待状态 |

同一任务在安全点交接执行权。入口完成时交付独立结果快照，命名入口的派生任务可继续运行至 scope 结束。
`main` 返回会停止实例内其余任务。实例关闭会停止准入、取消活动 scope 并等待清理，调用方停止等待后清理仍继续。
共享的 Host、Executor 和连接由创建方最后关闭。限额与进程隔离边界见[宿主能力](USAGE.md#宿主能力)。

### 热更新

Reloadable 实例先校验候选 Program，再在安全点核对基准版本并原子切换。已有执行沿用启动时的代码，
同标识、同类型的全局变量复用存储，旧代码按引用回收。[代码补丁](USAGE.md#热更新)与[服务替换](RPC.md#服务替换与关闭)分别提交。

## FFI 与 RPC

VM 通过 [ffi.Bridge](ffi/ffi.go) 调用宿主。每个实例拥有独立会话，异步完成经所属实例的事件队列交付。
Go 和 Rust 在宿主进程内执行，TypeScript 为每个实例创建独立 Worker。

| 组件 | 职责 |
| --- | --- |
| [MRPC 生成器](tooling/mrpc/gen/) | 将契约转换成各语言的类型、编解码器、客户端与服务适配器 |
| [Host](rpc/host.go) | 接入 FFI，管理会话准入与共享预算 |
| [RouteSet](rpc/route_set.go) | 固定方法、类型表与交付方式，持有服务租约、资源引用与待决结果 |
| [Endpoint](rpc/endpoint.go) | 管理连接、分片、流量控制和远端租约 |
| [Router](rpc/router/) | 选择服务实例，在挂载点之间映射资源引用 |
| [Gateway](rpc/gateway/) | 管理服务发布与连接准入 |

需要预留回复的调用在进入处理函数前逐跳收紧容量。Final 结果由服务端完成决策，Provisional 结果由消费方确认或丢弃。
含资源的结果使用 Provisional。
连接排空期间，已接纳的调用、结果决策、资源释放与续租仍可推进。使用方式见 [RPC 指南](RPC.md)。
