# 开发指南

本文集中维护环境、生成、验证、诊断和发布流程。公共用法见[使用指南](USAGE.md)与
[RPC 指南](RPC.md)，组件边界见[架构](ARCHITECTURE.md)，仓库修改约定见 [AGENTS.md](AGENTS.md)。

## 开发环境

Go 版本由 [Makefile](Makefile) 的 `GOTOOLCHAIN` 固定；Rust 最低版本见
[Cargo.toml](playground/runtime-rust/Cargo.toml)，TypeScript 工具使用 Node.js 24.11 或更高版本，具体约束见
[package.json](playground/runtime-typescript/package.json)。Go 依赖由 `go.mod` 选择并用 `go.sum` 校验，
Rust 与 Node.js 依赖使用各自的锁文件。

准备 Go、make、Cargo、rustfmt 和 Node.js 后，在仓库根安装依赖并补齐未随 Git 分发的镜像：

```bash
make deps artifacts
```

## 日常工作流

先运行行为所属包的目标测试，再按影响范围扩大验证。`make help` 列出全部入口。

```bash
make test TEST_PACKAGES='./compiler/semantic' TEST_FLAGS='-run TestName'
make test TEST_PACKAGES='./rpc/... ./integrations'
make race TEST_PACKAGES='./rpc/...'
make lint test build
```

`TEST_FLAGS` 替换默认 Go 测试参数；`-count=1` 只跳过 Go 测试结果缓存。`make check` 聚合下表中的
Go、Rust、TypeScript、互操作及扩展与脚本验证，需先执行 `make runtime-images` 准备两份测试镜像。
准备目标按提交的 manifest 补齐或重建本地镜像，消费目标校验工具链身份和压缩文件摘要。

| 测试镜像 | 使用它的目标 |
| --- | --- |
| `make runtime-execution-image` | Go 全包 test、coverage、race，Rust lint 与测试，TypeScript 测试与 benchmark |
| `make runtime-stdlib-image` | Rust 标准库测试（`test-rust`、`test-interop`） |

指定 `TEST_PACKAGES` 时，Go 由实际读取镜像的测试提示准备所需文件。Go fuzz 使用各目标的种子，
Rust benchmark 读取 crate 随附的示例。

| 改动范围 | 最低验证 |
| --- | --- |
| Go 实现或共享行为 | 目标测试；`make lint test build` |
| 并发、取消或资源生命周期 | 目标测试、失败清理；Go 对应包 race |
| compiler、stdlib、schema 或 generator | `make generate` 后运行所有消费方测试 |
| stdlib API 或源码注释 | `make doc` 和相关行为测试 |
| Rust 原生实现 | 目标 Cargo 测试；`make lint-rust test-rust` |
| TypeScript SDK 或 VM | `make test-typescript`（包含类型检查与构建） |
| RPC 跨语言契约 | 两侧测试；`make test-interop` |
| 编辑器扩展 / CI 与发布脚本 | `make test-vscode` / `make test-scripts` |
| 手写文档 | 链接、锚点、命令和示例 |

性能采样和严格期限测试应避开重型构建。受限环境可设置 `GOFLAGS=-p=1`、`GOMAXPROCS`、
`CARGO_BUILD_JOBS` 和 `RUST_TEST_THREADS`。交付前运行 `git diff --check` 并记录实际验证结果。

## 生成与派生物

根 [generate.go](generate.go) 是统一事实入口：

| 事实源 | 主要派生物 |
| --- | --- |
| `.mrpc` | Go、Mini-Go、Rust、TypeScript binding |
| `go.mod`、存在的 `go.sum`、`compiler/` 与 `runtime/bytecode/` 中的 Go 和 Mini-Go 非测试源码（排除输出本身） | `CompilerIdentity` |
| 标准库源码 | 包源码哈希、引用该包的执行镜像与相应测试 manifest |
| Go 字节码模型、反射子操作、计算扩展与宿主导入签名 | [字节码规范快照](spec/bytecode.json)和 Rust/TypeScript 描述 |
| 共享输入与预期 | 测试镜像、差分数据和 manifest |
| 词法、类型和固定 Unicode 数据 | grammar、字符表与名称表 |

```bash
make generate
make doc
```

`make generate` 更新绑定、契约、镜像和 manifest；`make doc` 单独从标准库注释生成
`docs/reference/`。仅准备未随 Git 分发的本地镜像时使用 `make artifacts`。
仓库内三个 Rust 示例各有独立源码目录，由同一生成流程调用 [Go CLI 导出执行镜像](USAGE.md#导出执行镜像)。
改变 schema、envelope 或缓存格式时同步更新所属版本或 identity，并核对 Git 差异。

新增或调整指令时，从 [opcode_contract.go](runtime/bytecode/opcode_contract.go) 更新契约并重新生成三端
描述。[descriptor.go](runtime/bytecode/descriptor.go) 拥有手写载荷表结构，字段模型位于
[payload.go](runtime/bytecode/payload.go)；生成器从这些事实源派生编解码与描述符分派。
同步检查 compiler 求值顺序、三个 loader、执行语义、资源计费和调试映射；跨端输入和预期放入
[共享测试数据](testdata/README.md)，后端特有构造留在所属测试中。

反射子操作的稳定编号、签名、装箱与隐式结果类型由[原语声明](runtime/bytecode/intrinsic.go)拥有。
子操作通过 `ReflectPayload.Op` 编码，共用输入、输出与释放表。有类型的计算操作在同一目录声明签名与助记符。
编译器将 `asm.Has` 编码为 `has_ops`，同一函数内的相同集合复用描述符。三端加载器校验入口、控制流和可选操作，
并在准备 Program 时合并跨函数的相同集合。每个后端从计算实现表绑定执行器与真实能力集合，
实例结合 Program 与自身策略为各 revision 预计算查询结果。已知可选操作即使本端缺少实现，也校验签名与能力守卫，
使同一镜像能够选择源码回退。

分支描述符保存可执行 PC；符号、CFG 与轮询使用同一编号。`switch_value` 保留静态整数／字符串 case，
`string_decode_rune` 同时写入 rune 与下一字节位置。调整多结果快路时，同时核对临时槽、直接局部输出与观察模式。
Go 分派计划复用包级常量索引；各后端按选定表示保留查找数据。

O1 可展开短直线汇编内核，O2 可展开带分支的内核与短分派函数。`build -trace-inline` 和 `run -trace-inline`
显示实际编译的调用点、展开决策和 HIR 成本。缓存命中时复用已有结果。
`bytecode.WriteDisassemblyWithSymbols` 用符号表中从 1 起算的 `inline_sites` 索引还原调用链，索引 0 对应物理帧。
维护这些规则时使用[跨端语料](testdata/runtime/source/stdlib_asm_dispatch/main.mgo)核对四种能力组合。
O2 按调用点收益、增长与深度预算展开跨包函数，支持字段 getter、反射 wrapper、固定引用字段及命名返回。
内联所需的真实帧与未知回调约束通过调用图 worklist 传播，递归 SCC 保留真实调用；外层 wrapper 可以展开并保留其中无法展开的调用。
defer/recover 和未知回调保持真实帧边界。trace 分别报告效果、递归、结构与预算限制。
内联保持实参求值顺序，每次激活重置命名返回；实际查询的候选体与效果摘要记录为缓存使用凭据，
缺失候选也参与核对。显式离线 PGO 按源码位置提升热点调用预算，用法见[离线 PGO](USAGE.md#离线-pgo)。
跨包与汇编调用的资格及增长预算集中在[源码内联](compiler/optimize/source_inline.go)，导出体复用包级摘要；函数改写后的内联分析使用对应的新 HIR。
包导出数据的 `InlineBodies` 保存可展开源码体，格式版本由 [export.go](compiler/cache/export.go) 管理。
内联体由 [inline-binary](cmd/mini-go-dev/inline_binary.go) 按 HIR 模型生成固定 schema 编解码。
每个函数独立编码，目录记录边界和摘要；缓存命中核对原始记录，编译使用时再解码函数体。
优化函数按需拥有 CFG、def/use、程序点保护和支配树，传播与活跃性使用基本块 worklist；
有界整数表达式范围用于比较折叠与无异常外提，循环外提在顺序进入的前置块初始化不变量。
函数实际变化后失效相关事实，工作预算耗尽保留原表达式。
JSON 的固定模型解码由 [bytecode-json](cmd/mini-go-dev/bytecode_json.go) 生成，字段分派同时检查重复键、未知字段和 null；
嵌套动态数据继续经过严格校验；差分测试以通用 schema 校验和 `encoding/json` 解码为独立参考。
执行代码的 `instructions`、`blocks`、`operands` 使用规范 padded base64 二进制区段：版本字节为 1，记录数量及字段使用规范 ULEB128 u32。
各端先检查版本、整数范围、剩余载荷和尾随数据，再执行类型、CFG、根映射与能力校验。编码规则由 [sections.go](runtime/bytecode/sections.go) 拥有，三端契约同步生成。
完整包体由 [bytecode-binary](cmd/mini-go-dev/bytecode_binary.go) 从 Go 模型生成 Go/Rust codec 与 TypeScript 读取 schema。
`MGB` 加版本字节标识包格式，区段目录使用 little-endian u32 的编号和长度；字符串池去重文本，
记录以字段掩码表示可选字段，整数使用规范 ULEB128，带符号数使用 ZigZag，集合以 0 和长度加一表示 nil 与内容。
代码区段沿用上述 packed 表示。外部输入先核对区段、宽度、计数、掩码和尾随数据，再执行语义校验。
包体在外层 JSON 中以规范 base64 字符串携带，摘要覆盖该 JSON 字符串的实际字节。
包体字符串内直接使用未转义的 base64 字符，三端在加载边界执行相同的编码约束。
`bytecode.CanonicalJSON` 提供结构化诊断投影；`EncodeJSON` 和 `EncodeExecutionImage` 交付执行产物。
镜像摘要只遍历 manifest，模块路径按 UTF-8 字节排序。

### 外部参考

Unicode 与标准库参考使用仓库固定的工具链和 SHA-256。只有更新参考源时才运行：

```bash
GOTOOLCHAIN=go1.27.1 go run ./cmd/mini-go-dev core-api snapshot
GOTOOLCHAIN=go1.26.6 go run ./cmd/mini-go-dev core-api snapshot -json-v1
GOTOOLCHAIN=go1.26.6 go run ./cmd/mini-go-dev core-api verify
```

普通生成使用已固定的参考，不刷新外部基线。

## 测试组织

| 行为 | 所属位置 |
| --- | --- |
| 单个 Go 包或 Rust/TypeScript 模块 | 对应包或模块 |
| 标准库行为 | 源码同目录的 `*_test.mgo` |
| 根 facade API | 根目录 |
| 跨 compiler/runtime 行为 | [integrations](integrations/README.md) |
| 多后端共享输入和预期 | [testdata](testdata/README.md) |

测试断言可观察行为、wire shape、缓存不变量和资源终态。跨语言命令由 Makefile 编排；重型测试复用
Mini-Go 缓存，缓存契约和故障注入使用隔离 backend。完整测试约定见 [AGENTS.md](AGENTS.md#测试规范)。

### Rust 验证

`make lint-rust` 检查格式、最小/单 feature 编译和完整 Clippy；`make test-rust` 覆盖 VM、
预编译镜像 DAP、RPC、Host 和 stdlib。`make test-interop` 验证 Go/Rust RPC 与 Go provider 标准库。

局部测试可传 `RUST_TEST_FLAGS` 或直接运行 Cargo。运行时测试使用 `test-release` profile，
正式发布和 benchmark 使用 `release` profile。feature 选择见 [Rust README](playground/runtime-rust/README.md)。

### TypeScript runtime

TypeScript VM 在实例 Worker 中执行由 Go 预编译的镜像。首次运行浏览器测试前安装
Playwright 浏览器，此后使用根 Makefile 完成构建与验证：

```bash
make deps runtime-execution-image
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make test-typescript
```

`make build-typescript` 通过 Vite 构建 Browser/Node 入口和 Worker，同时生成类型声明。
`make test-typescript` 在构建时执行一次源码和工具的 strict 类型检查，再执行静态规则与 Vitest。
测试覆盖 Node、浏览器、调试、RPC、Worker 生命周期，以及已安装包在 NodeNext 和 Bundler 下的类型解析。
独立运行 SDK 的 `npm run build` 或 `npm run lint` 也会检查类型。
`MINIGO_BROWSERS` 可筛选浏览器；`make pack-typescript` 生成 npm 包。
SDK 接入与部署见 [TypeScript README](playground/runtime-typescript/README.md)。

### Race、fuzz 与故障场景

```bash
make fuzz-list
make race
FUZZTIME=30s make fuzz
make fuzz FUZZ_PACKAGES='./compiler/... ./tooling/...' FUZZ_PATTERN='Parse'
```

`fuzz-list` 用于确认目标和总运行量；`FUZZTIME` 按目标计费，`FUZZ_PARALLEL` 控制 worker 数。
默认全包 `make race` 分别运行常规测试和 Go fuzz 种子，每组使用原有的包测试超时。
自定义 `TEST_PACKAGES` 或 `RACE_FLAGS` 时按所选参数运行一次。
语法终止性依赖 compiler 的确定性 limits。
故障场景由行为所属测试覆盖，包括输出写入中断、RPC 断开、迟到 FFI 回复、DAP 背压和实例清理。
复验时保留原始日志和 Go fuzz 失败种子。

## 缓存与性能

缓存路径由 `MINIGO_CACHE` 配置，用户操作和自定义 backend 接入见[编译缓存](USAGE.md#编译缓存)。

### 缓存诊断

```bash
go run ./cmd/mini-go cache inspect
go run ./cmd/mini-go cache verify
MINIGO_DEBUG=cachetrace=1 go run ./cmd/mini-go check main.mgo
MINIGO_DEBUG=cachehash=1,cacheverify=1 go run ./cmd/mini-go check main.mgo
```

`make cache-clean` 清理 Mini-Go 缓存，`make clean` 清理构建与覆盖率产物。冷启动实验使用隔离缓存；
日常验证保留缓存。

### 性能测量

使用 Go benchmark/pprof、`make bench-rust` 或 `make bench-typescript`。固定输入、预期结果、构建参数、
镜像 identity 和并行度，串行保留多轮原始采样；消融一次只改变一个机制。分别测量 VM 核心与公开 API、
加载与热调用、冷启动与缓存命中。原始结果和临时 profile 放在 `/tmp`。

报告至少包含 elapsed、逻辑 steps、dispatch、steps/s、高频 opcode、分配和回收工作量。Rust 精确 PC 采样按指令调度计数，按各 PC 的指令成本加权后得到逻辑步数。运行时消融使用
同一镜像，编译优化使用等价源码；执行器改动覆盖 Go、Rust、Node、Chromium 和 Firefox。性能测量用于诊断，
正确性测试仍以结果、生命周期和预算契约验收。

TypeScript 的 `profile: true` 记录 step、dispatch、opcode 和函数调用；`profileTiming: true` 增加逐步
self time。宿主分配使用 CPU/heap sampling 分析，不能用 guest allocation 或 JavaScript heap 差值替代。

`go test ./runtime -run '^$' -bench '^BenchmarkManagedMapLookup$' -benchmem` 测量已有受管 map 的整数和字符串键查询，
不含构造与插入。基准同时校验查询结果和 guest 分配不变；其宿主分配与端到端 VM 调用分别比较。

### 观测口径

| 指标 | 含义 |
| --- | --- |
| logical steps / dispatch / opcode | guest 工作量、解释器调度和指令构成 |
| PC profile | 函数、revision 和源码热点 |
| occupied / reserved / total allocated | 当前逻辑占用、待提交预留和累计分配 |
| collection、roots、references、copy | 回收频率与扫描、搬迁工作量 |
| resident bytes / RSS / JavaScript heap | VM 保留容量与宿主资源 |

逻辑存储成本的事实源是 [storage_cost.go](runtime/bytecode/storage_cost.go)，由生成器同步到三端；
物理布局与 guest 计费分开。共享向量见 [storage_cost.json](testdata/runtime/storage_cost.json)，
以实际执行后的账本增量验证。

### 执行计划

执行计划由 [控制流图](runtime/bytecode/control_flow.go)、[指令效果](runtime/bytecode/effects.go) 与各端帧布局共同准备。
Go 分离热操作与冷描述符，类型值引用不可变描述符；局部变量和临时值共用标量区与数据区，帧借用函数的静态布局。
加载器将标量输入固定为物理位置或常量位，准备紧凑操作；每个多基本块区间最多执行 64 条操作，区间退出时提交局部 PC。
Rust 将标量输入绑定为常量位或 bank 偏移，私有区间批量执行算术、分支和静态数值转换，再提交费用和 PC。
TypeScript 将相同事实编码为数值操作表，直接访问双 u32 整数区、浮点区和布尔区；精确观察模式共用原指令语义。

Go 的 global、upvalue、local 与临时值之间直接复制已准备的存储。string/slice 等 header 在读取时按值保存，
保留 backing 别名；后续源变量重绑不会改变已读取的 header。字符串索引只读目标字节，比较和 map 字符串键查询消费只读跨度，
rune 解码只读所需前缀。字段和元素 header 直接写入目标位置；宿主快照拥有独立展开的数据。
slice 构造直接分配零值 backing，聚合字面量从已准备的标量或存储位置构造。
聚合地址路径在加载时准备为字段偏移、元素 stride、索引位置和解引用步进。
短命间接读写位置可由 loader 证明后直接指向帧内数据；指针与 slice 在取址时固定 backing，逃逸地址使用稳定受管存储。
调用与返回优先在帧位置间传递，保留数组／结构体复制及 slice／指针别名；
存储复制和结果提交集中在 [register_transfer.go](runtime/register_transfer.go)。
同 revision 的嵌套位置调用借用父帧代码 pin，尾调用转移其拥有的 pin，跨 revision 调用独立保留与释放。
Go task 在活动调用期间保留最多 8 个、合计 1 MiB 的空闲帧，结束时归还模块池；超限或旧 revision 的存储立即释放。
普通 guest 调用与直接结果转移由 task 私有执行；初始化、等待和共享状态操作由 owner 处理。
帧计费使用 task 控制额度，数据页和 handle 在实际数据分配时租用。

Go 的标量类型断言按 concrete 身份读取描述并写入寄存器；接口与函数目标继续核对方法和签名。
静态 map 查询绑定键和值的布局，命中后直接传递目标存储，动态值边界按需解码；遍历读取完整键值对，占用状态与 generation 共同判定条目有效性。
TypeScript 的 header 传递和标量元素访问直接使用帧区与受管位置，slice 元素取址固定当时的 backing。
同 revision/function 的 Rust 帧池命中复用 bank 布局并清理运行期状态；TypeScript 返回值转移只进行一次类型准入检查。
channel、mutex 和 timer 在创建或导入时发布数据描述，复用布局注册表的类型图；热读按资源身份查询。
就绪的单 channel 操作直接交付，等待和多 case select 使用统一注册协议，保持相同的逻辑控制存储计费。

修改寄存器或位置访问时，核对命名类型、聚合值复制、共享别名、函数结束与 defer 期间的 GC 根和帧复用；修改区间调度时，核对精确
PollSteps、部分费用、异常 PC、分配重试与 owner 交接。跨端位置语义集中在
[register_locations](testdata/runtime/source/register_locations/main.mgo)，聚合位置、反射视图和动态调用使用
[stdlib_typed_views](testdata/runtime/source/stdlib_typed_views/main.mgo)。`FuzzPrivateExecutionSafepoints` 比较普通和观察模式，
交错精确轮询与搬移回收，并核对逻辑费用与分配；[typed_places](testdata/runtime/source/typed_places/main.mgo) 覆盖赋值位置、重绑与递归。
`FuzzScalarKernels` 对照类型化核与通用标量语义；`FuzzExecutionSections` 核对区段成功往返和失败后的目标完整性。
动态值回归核对不同存储表示下的展示、接口零值与集合展开；`FuzzDebugVariables` 核对分页结果及非法请求后的状态完整性。
[stdlib_execution_regions](testdata/runtime/source/stdlib_execution_regions/main.mgo) 覆盖多块循环、字段替换、接口调用和动态快照；调度故障使用 runtime 的生命周期与补丁 fuzz。

### 编译优化

O2 在现有 HIR 控制流上复用有界的纯表达式，并将单入口循环中的无异常不变表达式移入前置块。
CFG 共用局部变量的定义、使用与逃逸事实。仅用于字段投影的小型私有结构可替换为标量局部变量；单一定义支配调用时，已知 concrete 接口可直接绑定本包方法。
有界整数范围分析供比较折叠和循环值复用共享；只有证明除数非零时，整数除法与余数才能参与循环不变量复用。范围溢出退回类型边界，保留潜在异常和有副作用的求值。
字符串、slice 和 array 的私有长度／容量可参与不变量复用。地址、捕获、表达式内写入和变量覆写会限制优化；除零、索引和浮点求值顺序保持所属操作的规则。
最终降低前，基本块内的有界标量调度共用 def/use 和逃逸事实，按 RAW/WAR/WAW 依赖缩短活跃区间。
调用、内存、异常和能力查询作为边界，浮点表达式保持原求值结构；槽位、逻辑 PC 与符号随后统一冻结。
运行时的局部融合仍保留同镜像的费用、异常 PC 和每个合法轮询前缀；预算不足时执行对应单条指令。

Fixed 的 Go 证明读取 prepared 指令，Rust/TS 在压缩或冻结执行计划前建立相同事实。三端只在模块初始化完成后
复用已证明稳定的全局值或 header。能力查询读取所属 revision 的实例策略结果，不能由 Fixed 推断可选计算能力。

## 协议维护

### RPC 实现维护

公共用法见 [RPC 指南](RPC.md)，共享输入见 [共享测试数据](testdata/README.md#事实源与派生物)。

| 变更 owner | 必查内容 |
| --- | --- |
| schema / generator | 契约 identity、类型映射、四语言 codec 和原子输出 |
| FFI / result | 接收或丢弃、取消、迟到回复和未交付资源 |
| Endpoint | 顺序、背压、租约、分片和断线终态 |
| Router / publication | 路由快照、原子替换、旧 binding 和关闭责任 |
| TypeScript RPC | Worker、provider 清理和 Browser/Node 一致性 |

错误 metadata 同时经过本地 binding、Endpoint 回包和 Worker 序列化；维护错误转换时保留 headers、trailers，
并以 context 补齐状态中未设置的组。FFI 的参数、结果与 provider 事件沿用其二进制 envelope，
原生调用 context 和 VM scope 各自归所属 owner 管理。

Endpoint 线缆为 `minigo.rpc.endpoint.v13`：`MGRP` 版本 2 按消息种类编码，
`MGRF` 版本 1 承载物理分片。`minigo.rpc.contract.v3` 的方法描述固定交付方式，
Bind 固定 method slot 和生成的 `ValueTypes` 类型表；
Call 使用方法序号，schema codec 用短序号表达值类型。生成 codec 直接读写类型化字节，
`EncodedValues` 保留不可变载荷与资源位置；跨词汇表只流式转换类型头。动态 API 按需构造 Value。
MRPC FFI envelope 为 `minigo.mrpc.ffi/v6`，参数、结果和 provider 事件使用所属绑定的 schema。类型表、metadata、交付模式和 credit 修改需同步三端
及[共享 wire 语料](testdata/rpc/wire)。类型表计费和结果字节计费以编码大小为依据，
对象数量与值深度／元素上限分别约束元数据和动态结构。

Go 的[值编解码](rpc/value_codec.go)拥有动态与 typed 共用的 wire kind，
[raw 载荷](rpc/encoded.go)负责校验、类型头转换和资源位置映射；两者独立于 Endpoint 分帧。
共享 schema 语料同时核对动态解码、raw 解码和词汇表转换；varint fuzz 以标准库重新编码作为规范形式的独立参照。

数据消息的开始顺序单调递增，完成顺序允许交错；请求 ID 在首个分片校验。
发送按需物化一个分片，控制流最多连续推进 4 次后让可发送数据前进。
接收额度由组装器转交给调用或待处理回复，消费后通过 credit 控制帧归还。
临时结果持有字节计费直至决策、绑定关闭、租约到期或连接清理；测试同时核对这些路径的预算归还。

### 跨后端调试输入

根生成入口使用原生 `mini-go build`，从 `testdata/debug/source/` 生成执行镜像、补丁、独立符号和源码映射。
Go、Rust 和 TypeScript 的调试测试使用同一断点预期。执行镜像校验工具链身份，调试符号校验程序 hash。
更新 compiler 或字节码后先执行 `make generate`，再运行各消费端与安装包测试。

## CI 与发布

[publish.yml](.github/workflows/publish.yml) 编排验证和发布，[changes.yml](.github/workflows/changes.yml)
决定改动范围。修改 CI、打包或发布脚本后运行 `make test-scripts`。

Rust crate 与 npm 包使用同一提交快照版本。打包要求完整 Git 历史和干净工作区，生成的 metadata
用于核对发布产物与 registry。

```bash
make test-scripts
make release-package
make release-verify
```

产物默认写入 `build/release/`。自定义 `RELEASE_OUTPUT` 可选仓库外目录或仓库中忽略的构建目录下的子目录。
目标应为空目录、新路径或上次 Mini-Go 发布的专用目录，构建失败时保留旧输出。
验证会以独立 Rust、Node 和 Chromium consumer 解包使用。组件文档的跨目录引用以源码树为基准。
仅调试未提交内容时可设置 `RELEASE_FLAGS=--allow-dirty`；正式发布由 main push 在验证通过后执行。

## 编辑器扩展

运行 `make test-vscode` 会在 `vscode-ext/` 执行 `npm ci`、测试和打包，生成 `/tmp/mini-go.vsix`。
grammar 由根生成流程维护，用户配置见[扩展 README](vscode-ext/README.md)。
