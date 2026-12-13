# 架构

本文描述组件边界、主要数据流和状态所有权。公开 API 见[使用指南](USAGE.md)与
[RPC 指南](RPC.md)，构建、生成和验证流程见[开发指南](DEVELOPMENT.md)。

## 组件边界

| 路径 | 职责 |
| --- | --- |
| 根包 `minigo` | Go 嵌入入口，负责源码配置、编译和便捷执行 |
| `compiler/` | 解析、语义、类型、HIR、优化、链接和缓存 |
| `compiler/workspace` | 源码集合、包发现、目标选择与资源归属 |
| `compiler/format`、`compiler/doc` | 源码格式化、从语法和语义分析结果提取声明与注释 |
| `compiler/language`、`compiler/service` | 增量分析、语言查询和构建会话 |
| `runtime/bytecode/` | 字节码模型、执行镜像、调试符号和加载校验 |
| `runtime/` | Go VM、调度、资源限制、调试和热更新 |
| `playground/runtime-rust/` | Rust 原生 VM、DAP 和 RPC |
| `playground/runtime-typescript/` | Browser/Node VM、Worker API、调试和 RPC |
| `ffi/` | VM 与宿主之间的调用、会话和异步完成事件 |
| `rpc/`、`rpc/router/`、`rpc/gateway/` | binding 与 resource、路由、服务发布和传输 |
| `stdlib/` | 嵌入标准库源码、声明可选宿主能力 |
| `stdlib/host/` | Go 端的 provider、后端和装配入口 |
| `tooling/` | Mini-Go 与 MRPC 的格式化入口、文档渲染、LSP、DAP、MRPC 生成和一致性工具 |
| `cmd/` | CLI 与维护命令入口 |

```text
minigo ──> compiler ──> runtime/bytecode <── runtime ──> ffi
   └──────────────────────────────────────> runtime

compiler/workspace ──> stdlib
stdlib/host ──> stdlib、rpc、ffi
rpc/gateway ──> rpc/router ──> rpc ──> ffi
tooling ──> compiler facts、runtime debug API
cmd ──> library packages
```

compiler 拥有源码级语义，runtime 只消费低级执行镜像。宿主调用通过 `ffi.Bridge` 注入，RPC 通过
FFI 和生成源码扩展；compiler 与 runtime 不依赖 RPC 实现。命令入口只处理参数和进程生命周期，
可复用逻辑留在所属 library 包。这些依赖方向由
[check-boundaries.sh](scripts/check-boundaries.sh) 检查。

内置标准库以 `stdlib.Open()` 的只读源码树参与编译。`compiler/workspace` 保留内置文件的来源，
`goimpl/` 由标准库内部使用。文档命令从 `compiler/doc` 读取所选包的公开声明，
由 `tooling/doc` 解析链接并渲染 Markdown，输出目录由 CLI 管理。

Go 和 Rust VM 在宿主进程内执行，实例各自拥有可变状态和限额。宿主负责选择 provider，
管理进程权限和系统资源。命令行与嵌入的授权方式见[宿主能力](USAGE.md#宿主能力)。

TypeScript 的浏览器和 Node.js 入口负责平台适配。共用的运行时为每个实例创建独立 Worker。
`rpcUrl` 在实例 Worker 中建立会话，`connectRPC` 使用单独的 RPC Worker。两条路径共用 Endpoint 和传输实现。

## 编译与分发

```text
源码与资源
  → workspace 源码快照、header 与包依赖图
  → parser / semantic / 结构化类型
  → 按需泛型特化与具体类型检查
  → typed HIR / 优化
  → 冻结 Package 与独立导出、符号
  → 入口链接与可达性裁剪
  → ExecutionImage + 可选 ProgramSymbols
```

`compiler/workspace` 负责逻辑导入前缀、包发现、构建标签、资源和源码位置。CLI、LSP、DAP
与嵌入 API 共用这套规则。`SourceSnapshot` 持有源码和资源。测试构建从快照派生包内测试包、
外部测试包和入口，诊断与调试符号指向原始文件。

`compiler/types` 以结构化模型表达类型语义。源码、字节码、RPC 和展示边界使用
[规范文本](compiler/types/format.go)。泛型实例由定义包、声明和具体类型实参确定。
导出数据保留包名、模板约束和定义包绑定。默认导入名取自依赖的包声明，包名参与增量分析的导出摘要。
消费包特化导入模板时，按词法作用域解析局部变量，闭包可引用外层绑定。
消费包独立生成布局与方法，加载器核对同一类型的布局和方法签名。
`unsafe` 的布局查询在语义检查或泛型特化时求值，与反射共用 64 位逻辑布局。

源码文本采用 UTF-8，字符串值、结构体标签和反射字段元数据保留原始字节。
[类型模型](compiler/types/bytes.go)负责标签的无损序列化，字节码和三个运行时保持相同的字节语义。
调试器和宿主接口在展示或传递文本时选择对应编码，见[字节码与镜像](DEVELOPMENT.md#字节码与镜像)。

`compiler.Result.Packages` 的不可变包句柄共享代码、导出数据与符号。链接器解析跨包绑定，
按入口裁剪可达代码。镜像身份覆盖清单和包代码摘要，调试符号单独绑定该镜像。
三个后端在发布 `Program` 前校验镜像、核对当前加载限额并准备只读执行计划。
编译器推导汇编函数所需的可选指令，加载器校验能力守卫。实例可用的指令取后端实现、
Program 策略与实例策略的交集，详见[手写 VM 汇编](USAGE.md#手写-vm-汇编)。

源码、资源和 `.mrpc` 声明是分发边界。执行镜像、生成绑定与编译缓存属于当前工具链的派生物，
更新方式见[生成与派生物](DEVELOPMENT.md#生成与派生物)。

### 缓存

编译器为一次构建冻结源码、依赖、配置和限额。缓存查询、加锁、写入与诊断材料共用该快照。
请求 context、宿主对象与凭据只在请求期间使用。分析、代码和独立符号按各自输入失效。
代码模式和显式 PGO 摘要参与编译身份。跨包内联按调用者实际查询的候选体和调用约束核对缓存，
包括查询时缺失的候选。

编译会话拥有有界临时缓存，关闭时释放。注入的共享缓存由创建方管理。
接入见[编译缓存](USAGE.md#编译缓存)，维护见[缓存与性能](DEVELOPMENT.md#缓存与性能)。

## 执行状态与生命周期

| 对象 | 所拥有的状态 |
| --- | --- |
| Engine / compiler session | 源码注册、配置、增量输入和请求协调 |
| Program | 可共享的不可变代码、类型元数据和符号 |
| Instance | globals、模块初始化、revision、调度器、限额和 FFI Session |
| Execution / scope | 一次入口及其 task、timer、FFI 调用和累计费用 |
| Task | 帧、局部值、defer、调用链和等待状态 |
| Host / Bridge / backend | 嵌入方管理和关闭的共享宿主实现 |

### 调度与存储

Go 和 Rust 的共享执行句柄通过有界执行器推进任务。Rust 的底层 `instance::Instance` 由单一调用方推进。
TypeScript VM 在实例 Worker 中单线程执行。每个运行中的任务由唯一执行者持有，
调度器在安全点交接共享状态。异步宿主调用将完成事件交还给所属实例，结果只接收或丢弃一次。

Program 共享类型、布局与执行计划，Instance 持有运行期值。帧间传递遵循值复制和别名语义。
宿主快照拥有独立数据，帧复用时清除运行期引用。引用根覆盖函数结束和 defer 执行期间的活跃值。
函数 range 的直接 defer 注册到外围源码调用，沿用其退出顺序。

guest 限额覆盖逻辑工作量和受管存储，resident 限额还包括池中保留的空闲容量。
宿主堆、进程 RSS 和编译缓存单独观测。执行计划按逻辑 PC 计费，精确轮询和单步调试可在指令边界停止。
验证入口见[执行计划](DEVELOPMENT.md#执行计划)。

### 入口、作用域与关闭

1. 入口完成时，VM 按结果预算交付宿主快照。命名入口返回后，执行器继续推进派生任务，
   直至整个 scope 结束。`main` 返回则终止实例中的其余任务。
2. Go 命名 scope 的期限覆盖派生任务。宿主时钟触发到期，实例执行取消。任务准入超限由触发它的
   scope 结算，未恢复的后台 panic 会使实例失败。
3. 实例关闭时停止接纳新工作，取消活动 scope，等待任务、定时器和 FFI 会话结束。
   取消一次关闭等待后，已开始的清理仍会继续。共享 Host、Executor、连接和后端由创建方在最后关闭。

Go 宿主可跨实例共享[服务预算](USAGE.md#共享服务预算)。构建名额在编译和镜像准备结束时归还，
请求名额在整个 scope 结束时归还，实例名额在关闭后归还。宿主显式管理保留结果的额度。

## 语言服务与调试

原生 Go 负责源码工作区、语义查询、LSP 和从源码启动 DAP。Go CLI、Go 嵌入 API 和调试器共用编译流程。
Rust DAP 和 TypeScript 调试会话加载 Go 构建的执行镜像，使用独立符号绑定断点，通过源码映射展示同一版本的文本。
符号的 `program_hash` 必须匹配镜像。恢复执行后，旧的 frame 和变量引用失效。

## 热更新

`CodeMode` 独立于优化等级。默认 Fixed 固定代码图，实例内的全局变量和集合仍可修改。
Reloadable 模式先完整准备候选 Program，校验入口、能力及共用的命名类型。已有命名结构的
字段布局或标签变化会返回 `type_shape_changed`。提交时在实例安全点核对基准 revision 并原子切换，
准备或提交失败时保留原状态。

每次执行固定启动时的 revision。静态调用、模块初始化和导出读取沿用该版本，函数值持有其目标代码。
相同 ID 且类型相同的全局变量复用存储，其他全局变量使用新存储。旧代码按实际引用保留和回收。
FFI 会话和 RPC 资源可跨版本存续，服务发布与代码补丁分别提交。公开操作见[热更新](USAGE.md#热更新)。

## 标准库与 RPC

标准库的纯逻辑位于 [stdlib/src](stdlib/src/)，能力声明随标准库源码提供。
工作区按内置文件的来源、路径和内容摘要识别 `goimpl/` 的导入权限。附加源码与内置包合并后仍按文件判断。
`recover` 需要的运行时错误类型由编译器隐式引入，应用单独提供源码时也可用。
[stdlib/host](stdlib/host/) 装配控制台、文件系统和环境等 provider。实例配置提供时钟与熵源。
编译器将外部能力调用降为 `call_import`，实例创建和热更新都校验准入条件。
反射原语绑定到字节码子操作，反射调用和通道操作沿用普通调用帧与调度器。

| 组件 | 管理的状态与边界 |
| --- | --- |
| FFI 会话 | 接收动态字节路由或具名方法调用，向所属 scope 交付结果，处理迟到回复 |
| MRPC 生成代码 | 按契约身份绑定方法，依据 schema 编解码参数与结果。Go 和 Mini-Go 共用[编解码生成逻辑](tooling/mrpc/gen/go_codec.go) |
| RPC binding | 持有所选 provider 的租约，跟踪资源引用和待决结果 |
| Endpoint | 管理连接、分片、收发窗口、租约与待决结果。接收额度随载荷转交消费者，用完归还 |
| Gateway | 管理服务发布和连接准入，跨连接限制网络存储与 handler 数量 |
| Router | 按路由策略选择 provider，绑定后固定服务实例，资源随所属 binding 回收 |

纯数据结果在服务端完成决策，含资源的结果等待消费方确认。排空连接时，已接纳的调用、结果决策、
资源释放和续租继续推进。操作流程见 [RPC 指南](RPC.md)，协议版本与验证见[开发指南](DEVELOPMENT.md#rpc-实现维护)。
