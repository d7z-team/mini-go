# 架构

本文描述组件边界、主要数据流和状态所有权。公开 API 见[使用指南](USAGE.md)与
[RPC 指南](RPC.md)，构建、生成和验证流程见[开发指南](DEVELOPMENT.md)。

## 组件边界

| 路径 | 职责 |
| --- | --- |
| 根包 `minigo` | Go 嵌入 facade：源码配置、编译入口和便捷执行 |
| `compiler/` | 解析、语义、类型、HIR、优化、链接和缓存 |
| `compiler/workspace` | 源码集合、包发现、目标选择与资源归属 |
| `compiler/language`、`compiler/service` | 增量分析、语言查询和构建会话 |
| `runtime/bytecode/` | 字节码模型、执行镜像、调试符号和加载校验 |
| `runtime/` | Go VM、调度、资源限制、调试和热更新 |
| `playground/runtime-rust/` | Rust 原生 VM、DAP 和 RPC |
| `playground/runtime-typescript/` | Browser/Node VM、Worker API、调试和 RPC |
| `ffi/` | VM 与宿主之间的调用、会话和异步完成事件 |
| `rpc/`、`rpc/router/`、`rpc/gateway/` | binding 与 resource、路由、服务发布和传输 |
| `stdlib/`、`stdlib/host/` | 标准库源码与能力声明；可选 Go 宿主实现 |
| `tooling/` | 格式化、文档、LSP、DAP、MRPC 和一致性工具 |
| `cmd/` | CLI 与维护命令入口 |

```text
minigo ──> compiler ──> runtime/bytecode <── runtime ──> ffi
   └──────────────────────────────────────> runtime

stdlib/host ──> stdlib、rpc、ffi
rpc/gateway ──> rpc/router ──> rpc ──> ffi
tooling ──> compiler facts、runtime debug API
cmd ──> library packages
```

compiler 拥有源码级语义，runtime 只消费低级执行镜像。宿主调用通过 `ffi.Bridge` 注入，RPC 通过
FFI 和生成源码扩展；compiler 与 runtime 不依赖 RPC 实现。命令入口只处理参数和进程生命周期，
可复用逻辑留在所属 library 包。这些依赖方向由
[check-boundaries.sh](scripts/check-boundaries.sh) 检查。

TypeScript 的 Browser/Node 入口适配平台。每个 VM 实例拥有自己的 Worker。实例的 `rpcUrl` 在该 Worker 内
建立 RPC 会话并通过 FFI 接收 VM 请求。独立使用 SDK 的 `connectRPC` 时，连接由单独的 RPC Worker 管理。
两种入口共用 Endpoint 和传输实现。

## 编译与分发

```text
源码与资源
  → workspace 源码快照、header 与包依赖图
  → parser / semantic / 结构化类型
  → typed HIR / 泛型特化 / 优化
  → 冻结 Package 与独立导出、符号
  → 入口链接与可达性裁剪
  → ExecutionImage + 可选 ProgramSymbols
```

`compiler/workspace` 统一包发现、逻辑导入前缀、资源和源码位置，CLI、LSP、DAP 与嵌入 API 共用该装配规则。
类型语义使用 `compiler/types` 的结构化模型；canonical text 只在源码、字节码、RPC 和展示边界解析。
`SourceSnapshot` 拥有源码和资源，复用有界的目标选择与 header；公开可变数据通过副本交付。
`compiler.Result.Packages` 保存 `cache.CompiledPackage` 句柄，共享不可变代码、导出与符号。
`bytecode.Package` 拥有一次建立的局部校验事实、CFG、编码和代码摘要，编辑使用 `Copy`。
后端通过只读代码视图遍历指令，显式复制声明、操作数和所需描述符；函数执行计划按引用共享。
Go Program 仅保留准备后的执行数据与独立符号形状，包体编码和加载中间数据随加载结束释放。

各 runtime 在发布 `Program` 前完整校验镜像，并准备不可变的执行元数据。加载失败不会暴露部分结果；
调试符号具有独立身份，必须与执行镜像匹配。三端 loader 使用 Go 契约生成的身份、指令及操作数类型和数量校验镜像。
镜像在 JSON envelope 中携带完整二进制包体，字符串池、类型、常量、声明与代码各按区段读取。
逻辑 PC 和独立符号映射保持一致。
包代码身份覆盖包体字节，导入需求声明模块与导出契约；镜像身份覆盖 manifest 和所绑定包的代码摘要。
链接校验跨包绑定，并从冻结包派生可达内容。Go loader 复用局部证明，按当前请求重新核对限额；
Rust 和 TypeScript 在外部字节边界建立各自的局部证明。

编译器从具名汇编函数的调用图推导所需指令，将能力查询编码为 `has_ops`。加载器验证每条可达调用边和
可选指令所需的前提。可用集合是后端实际实现、Program 策略与实例策略的交集，实例按该集合选择源码分支。
热补丁保留实例策略，并绑定目标 Program 的实现与策略。断点、轮询与燃料均按最终镜像的逻辑 PC 处理。

HIR 标签在 emit 时解析为数值目标，镜像与执行计划共用可执行 PC。整数和字符串的静态 `switch` 保留值与目标，
后端按分支规模准备比较链、稠密整数表或稀疏查找；动态 case 按源码顺序求值。
字符串 range 使用 `string_decode_rune` 一次取得 rune 与下一字节位置，非法 UTF-8 每次推进一个字节。

源码、资源和 `.mrpc` 声明是分发边界。执行镜像、生成 binding、缓存与工具链契约
属于当前工具链的派生物，更新方式见[生成与派生物](DEVELOPMENT.md#生成与派生物)。

### 缓存

分析和构建缓存按源码、依赖、配置与有效限制标识。缓存保存经过验证的不可变快照；请求 context、宿主对象
和凭据不进入长期缓存。backend 生命周期由创建者管理，公开接入见[编译缓存](USAGE.md#编译缓存)，维护方式见
[缓存与性能](DEVELOPMENT.md#缓存与性能)。
编译 action 在进入缓存前冻结输入和身份，查询、加锁与写入复用同一快照。
公开输入副本与诊断材料也从该快照交付，保持缓存身份和可观察材料一致。
依赖导出契约、内联体与调用边界摘要分别标识。摘要只记录真实帧、未知回调和递归约束；缓存核对调用者实际使用的候选体和摘要，包括当时缺少的候选；
无关函数体或效果变化可复用调用者。候选体按实际调用目标解码。代码模式和显式 PGO 摘要进入编译 action，
分析、代码和独立符号各按所属输入失效。

## 执行状态与生命周期

| 对象 | 所拥有的状态 |
| --- | --- |
| Engine / compiler session | 源码注册、配置、增量输入和请求协调 |
| Program | 可共享的不可变代码、类型元数据和符号 |
| Instance | globals、模块初始化、revision、调度器、限额和 FFI Session |
| Execution / scope | 一次入口及其 task、timer、FFI 调用和累计费用 |
| Task | 帧、局部值、defer、调用链和等待状态 |
| Host / Bridge / backend | 嵌入方管理和关闭的共享宿主实现 |

Go 和 Rust 通过有界执行器推进可恢复 task；TypeScript VM 在实例 Worker 中单线程推进。task 私有状态由
唯一执行者持有，共享状态只在明确的安全点修改。调度器负责互斥交接和纳秒定时器。异步宿主调用通过 owner event 返回。

Program 保存跨实例共享的类型和布局计划，Instance 保存运行期值、受管存储和回收状态。参数、返回值、
赋值和快照遵守语言值语义及别名规则；传给宿主的快照独立拥有数据。帧与受管存储可以复用，但复用不能让
上一次执行的引用或 revision 泄漏到下一次执行。

编译器在寄存器降低后共用控制流图完成槽分配和基本块投影，loader 使用相同 PC 准备执行位置和引用根。
引用根覆盖指令入口和函数结束位置，命名返回值在完成与 defer 执行期间保持存活。
指令效果由 bytecode 契约生成到三端，记录异常、分配、共享访问、调用与挂起边界。
各端从已校验镜像准备不可变执行计划，在动态类型与宿主边界投影通用值。
标量计划绑定实际 bank 位置、常量和运算核；header 传递复制读取时的描述，集合操作直接消费目标存储。
准备后的布局随代码复用，帧池只重置其拥有的运行期状态。

私有执行区间使用有界费用额度，不能直接完成的操作交回 owner 事务。借用的只读页跨度在 owner 交接时失效。
每条逻辑指令保留自身 PC 与费用，精确轮询或额度不足时执行合法前缀。
帧复用由 task 与模块池管理，task 结束时交还存储；模块池按当前 revision 和容量限额接收。
池保留的空闲容量计入 resident；聚合值在帧间直接复制存储，跨生命周期发布时取得独立所有权。
代码引用随调用保留和释放，跨 revision 调用独立持有目标代码。具体表示与维护检查见[执行计划](DEVELOPMENT.md#执行计划)。

动态值按值保存 concrete 类型与数据描述，类型目录拥有独立类型图；接口快照独立于可复用帧。
展示投影按 concrete 数据展开动态值，接口的 nil 与零值判断仍使用接口本身的语义。

guest 限额覆盖逻辑工作量和受管存储，resident 限额覆盖 VM 为这些状态保留的物理容量。分配、回收、取消
和热更新在 owner 控制的安全点完成；宿主 heap、进程 RSS、JavaScript heap 与编译缓存单独观测。具体指标
口径见[缓存与性能](DEVELOPMENT.md#缓存与性能)。

入口结果和 scope 结束是两个事件：入口返回后，其派生 task 仍可能继续运行；main 返回会终止实例中的其余
任务。Go 实例发布入口终态并释放前台执行句柄后，会唤醒执行器继续推进剩余 scope。取消和预算属于 scope，未恢复的后台 panic 会使实例失败。

关闭 Instance 会停止接纳工作、取消活动 scope，并等待 task、timer 和 FFI Session 收敛。取消一次关闭等待
不会撤销已经开始的清理。共享 Host、Executor、连接和 backend 应在使用它们的实例完成清理后由创建者关闭。

FFI 回调应快速返回。阻塞工作交给宿主执行器，完成结果再交回所属 owner；每个结果最终只接收或丢弃一次，
失败、取消和迟到结果仍由原 owner 清理。

## 语言服务与调试

原生 Go 负责源码工作区、语义查询、LSP 和从源码启动 DAP。Go CLI、Go 嵌入 API 和调试器共用编译流程。
Rust DAP 和 TypeScript 调试会话加载 Go 构建的执行镜像，使用独立符号绑定断点，通过源码映射展示同一版本的文本。
符号的 `program_hash` 必须匹配镜像。恢复执行后，旧的 frame 和变量引用失效。
Go 调试器展开接口内的集合，受管 slice 与 map 按存储身份复用当前暂停期间的变量引用。

## 热更新

镜像的 `CodeMode` 独立于优化等级：默认 Fixed 固定代码图，Reloadable 保留 revision 更新契约。
Fixed 的全局稳定事实由已验证指令中的写入和地址逃逸建立，初始化完成后才绑定值或 header 快路。
每个实例独立绑定缓存，依赖模块克隆只继承稳定事实。slice header 的稳定性与 backing 内容的可变性分别处理。
缓存保留句柄或自有字节，不跨 GC 保留裸 payload 指针。

Reloadable 热更新先完整准备候选 Program，再在 Instance 安全点原子提交。准备阶段校验候选镜像、入口、能力和两版
共用的命名类型。已有命名结构的字段名称、顺序、类型、标签与嵌入方式必须一致，否则返回
`type_shape_changed`，当前 revision 继续运行。提交时核对基准 revision。每次 execution 在开始时取得
不可变 revision 快照。包内及跨包声明函数静态绑定调用方 revision；导出读取和模块初始化也使用该快照。
获取函数值时固定其代码归属，函数类型变量仍读取实际存储的动态值，defer、反射调用和函数类型元数据查询沿用该目标。
全局绑定与模块初始化状态由所属 revision 管理，活动调用在补丁后进入新帧时仍能访问原有单元；
复用的 global 在不同 revision 间共享同一存储，模块表和初始化完成状态分别保留。

相同 ID 且类型相同的 global 复用原存储；新增或类型变化的 global 使用新存储。旧 revision 由实际代码引用
保留，无引用后随回收释放。FFI Session 与 RPC resource 可以跨代码 revision 存续，因此代码补丁和服务
publication 替换是两个独立事务。公开操作见[热更新](USAGE.md#热更新)。

## 标准库与 RPC

标准库纯逻辑位于 `stdlib/src`；console、文件系统和环境等宿主能力由 provider 注入。能力声明参与实例创建
和补丁准入。编译器把外部能力调用降为 `call_import`，链接后的导入描述随 revision 发布。墙钟与熵由实例
配置提供，动态字节服务与具名 MRPC 方法交给 FFI Session。具名方法优先走契约适配器，建立前明确报告路由
不可用时可走字节路由。已建立的调用由所属 scope 接收完成事件或丢弃迟到的结果。

使用反射时，链接器为结构类型写入只读字段目录和带相对偏移的记录。标准库扫描名称，只解码命中字段的偏移、
标志与标签。动态结构使用相同格式。类型视图持有所属 revision，比较和 map 键使用规范类型身份。子类型和
方法代码按需解析，具体方法的 `Method.Type` 与 `Method.Func.Type()` 共享同一函数类型。

编译器将反射原语绑定到核心指令 `reflect` 的数值子操作。加载时校验子操作及寄存器签名，并为当前 revision
准备执行计划。`reflect value.call` 使用普通 guest 调用帧，收发和选择通过调度器等待与恢复。map 长度和通道缓冲状态直接读取当前容器，
map 遍历保存条目标识，读取时核对当前条目。反射值以类型、值、目标位置和权限位承载；标量读写与长度、零值查询
按需访问当前值，标量读取按结果类型直接写入目标位置。普通反射值持有值副本，可写视图持有受管位置。
Go 接口调用点缓存属于实例的代码 revision，每个调用点保留最多四个不可变目标，命中通过原子读取取得方法索引与 receiver 适配计划。

标准库在源码中选择字节查找与 SHA-224/256 的分块路径。调用计算指令前，查找代码确保跨度至多 4096 字节，
哈希代码确保每块恰好 64 字节。[手写 VM 汇编](USAGE.md#手写-vm-汇编)

RPC 按契约身份绑定客户端与 provider，resource 属于创建它的 binding。
生成 codec 直接消费绑定 schema；FFI 与网络边界验证不可变载荷，动态 handler 才构造动态值树。
调用观测由各自 owner 记录编码、队列、写出、等待、解码、handler 与结果决策，响应等待包含对端执行。

Endpoint 管理连接、传输、发送队列、接收窗口和待决结果的字节计费；组装完成后将接收额度交给调用或回复消费者，
消费后归还 credit。Gateway 通过共享 Budget 约束所有连接的网络存储与 handler 准入。
Bind 准备方法序号和类型表；纯数据 Final 结果在服务端完成决策，resource Provisional 结果等待消费方确认。
drain 保留已接纳调用、决策、释放和续租，连接终止后的等待 API 负责确认 owner 清理。

Router 管理服务选择，在转发时映射资源身份并保留数据字节。Publication 与 Gateway 管理发布。
MRPC 仓库只在整批契约校验成功后发布新快照。公开用法见 [RPC 指南](RPC.md)。
