# 架构

[使用指南](USAGE.md)和 [RPC 指南](RPC.md)描述公开行为，[开发指南](DEVELOPMENT.md)说明构建、生成与验证。

## 组件边界

箭头指向依赖。根包 `minigo` 提供 Go 嵌入入口，命令集中在 `cmd/`，可复用实现归所属库包。

```text
minigo ──> compiler ──> runtime/bytecode <── runtime ──> ffi
   └──────────────────────────────────────> runtime

compiler/workspace ──> stdlib
stdlib/host ──> stdlib、rpc、ffi
rpc/gateway ──> rpc/router ──> rpc ──> ffi
tooling ──> compiler facts、runtime debug API
cmd ──> library packages
```

compiler 负责源码语义，runtime 消费字节码。两者共用类型、目标与字节码模型。
VM 通过 `ffi.Bridge` 调用宿主。RPC 通过 FFI 和生成源码接入，具体依赖限制见[边界检查](scripts/check-boundaries.sh)。

[stdlib](stdlib/) 通过 `stdlib.Open()` 提供只读源码树，[能力声明](stdlib/capability.go)单独维护。纯逻辑与同包适配位于 [src](stdlib/src/)。
工作区按文件来源、路径和摘要判断标准库专用 [goimpl](stdlib/src/goimpl/) 的导入权限。
[stdlib/host](stdlib/host/) 装配控制台、文件系统和环境等 provider，时钟与熵源由实例配置提供。
编译器将外部能力调用降为 `call_import`，实例创建和热更新都校验准入条件。

## 从源码到执行镜像

```text
源码与资源 → workspace 快照与依赖图 → 解析、语义与泛型特化
          → typed HIR 与优化 → 冻结包、导出数据与符号
          → 入口链接与可达性裁剪 → ExecutionImage + 可选 ProgramSymbols
```

- `compiler/workspace` 统一处理逻辑导入前缀、包发现、构建标签与资源。CLI、LSP、DAP 和嵌入 API 共用这套规则。
  测试包与入口从源码快照派生，诊断和符号指向原始文件。
- `compiler/types` 保存结构化类型，规范文本用于源码、字节码、RPC 与展示边界。泛型实例由定义包、声明和具体类型实参确定。
  导出数据保留包名、模板约束和定义包绑定。加载器核对跨包类型布局与方法签名。
- 源码文本采用 UTF-8，字符串值、结构体标签和反射字段元数据保留原始字节。[标签编码](compiler/types/bytes.go)支持无损往返。
  `unsafe` 布局查询与反射使用相同的 64 位逻辑布局。
- 源码、资源和独立的 `.mrpc` 契约是分发边界。生成的 `.mgo` 作为普通源码编译。
  执行镜像、绑定与缓存属于当前工具链的[派生物](DEVELOPMENT.md#生成与派生物)。
- 镜像身份覆盖清单和包代码摘要。Go、Rust 与 TypeScript 加载器发布 Program 前校验版本、限额与能力守卫，
  准备只读执行计划。可选指令取后端实现、Program 策略与实例策略的交集。

### 缓存与调试

编译器冻结一次构建的源码、依赖、配置和限额。[缓存操作](compiler/cache/action.go)的查询、锁定、写入与诊断材料共用该快照。
请求 context、宿主对象与凭据保持瞬态。分析、代码与符号按各自输入失效。代码模式和显式 PGO 摘要参与编译身份，
跨包内联还核对实际查询的候选体与调用约束，包括先前缺失的候选。会话关闭时释放有界临时缓存，共享缓存由创建方管理。

Go 提供源码分析、语言查询、LSP 和源码 DAP。Rust 与 TypeScript 调试会话加载执行镜像、独立符号与源码映射。
符号的 `program_hash` 必须匹配镜像，恢复执行后旧 frame 和变量引用失效。

## 执行状态与生命周期

| 对象 | 所拥有的状态 |
| --- | --- |
| Engine / 编译会话 | 源码注册、配置、增量输入与请求协调 |
| Program | 可共享的不可变代码、类型元数据、执行计划和符号 |
| Instance | 全局变量、模块初始化、revision、调度器、限额和 FFI 会话 |
| Execution / scope | 一次入口及其任务、定时器、FFI 调用和累计费用 |
| Task | 帧、局部值、defer、调用链和等待状态 |

Go 和 [Rust](playground/runtime-rust/README.md) 在宿主进程内执行，宿主选择 [provider](USAGE.md#宿主能力) 并控制进程权限。
共享句柄通过有界执行器推进任务，Rust 底层 `instance::Instance` 由单一调用方推进。
[TypeScript](playground/runtime-typescript/README.md) 的浏览器和 Node 入口适配平台，共用 runtime 为每个实例创建独立 Worker。
`rpcUrl` 在实例 Worker 中连接，`connectRPC` 使用独立 RPC Worker。

运行中的任务由唯一执行者持有，调度器在安全点交接状态。帧间传递遵循值复制和别名语义，宿主快照拥有独立数据。
引用根覆盖函数退出和 defer 执行期间的活跃值，帧复用时清除运行期引用。
逻辑费用按指令 PC 与受管存储计算，resident 限额还包括池中保留的空闲容量。精确轮询与调试可在指令边界停止。

1. 入口完成时按结果预算交付宿主快照。命名入口的派生任务继续执行到 scope 结束，`main` 返回会停止实例内其余任务。
2. Go 命名 scope 的期限覆盖派生任务。任务准入超限由触发它的 scope 结算，未恢复的后台 panic 会使实例失败。
3. 实例关闭时停止接纳新工作，取消活动 scope，等待任务、定时器和 FFI 会话结束。取消一次关闭等待后，清理仍继续。
   共享 Host、Executor、连接和后端由创建方最后关闭。[服务预算](USAGE.md#共享服务预算)按构建、scope、实例与宿主保留结果分别归还。

### 热更新

Fixed 固定代码图，全局变量和集合仍可修改。Reloadable 先准备候选 Program，校验入口、能力与共用命名类型。
在实例安全点核对基准 revision 并原子切换，准备或提交失败保留原状态。

执行固定启动时的 revision。静态调用、模块初始化和导出读取沿用该版本，函数值保留目标代码。
同 ID 同类型的全局变量复用存储，旧代码按实际引用回收。FFI 会话和 RPC 资源可跨版本存续，
[代码补丁](USAGE.md#热更新)与[服务发布](RPC.md#服务替换与关闭)分别提交。

## FFI 与 RPC

| 组件 | 管理的状态与边界 |
| --- | --- |
| FFI 会话 | 接收动态字节路由或具名方法调用，向所属实例投递异步事件，处理取消与迟到回复 |
| MRPC 绑定 | 按契约身份确定方法、类型表与交付方式。Go 和 Mini-Go 共用[编解码生成逻辑](tooling/mrpc/gen/go_codec.go) |
| RPC binding | 持有所选 provider 的租约，跟踪资源引用和待决结果 |
| Endpoint | 管理连接、分片、收发窗口、租约与待决结果。接收额度随载荷转交消费者，用完归还 |
| Gateway | 管理服务发布和连接准入，跨连接限制网络存储与 handler 数量 |
| Router | 按策略选择 provider，绑定后固定服务实例，资源随所属 binding 回收 |

数据消息依序开始，分片完成可以交错。纯数据结果在服务端完成决策，含资源的结果等待消费方确认。
结果只接收或丢弃一次。排空连接时，已接纳的调用、结果决定、资源释放和续租继续推进。
