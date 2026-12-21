# 开发指南

本文集中维护环境、生成、验证、诊断和发布流程。公共用法见[使用指南](USAGE.md)与
[RPC 指南](RPC.md)，组件边界见[架构](ARCHITECTURE.md)，仓库修改约定见 [AGENTS.md](AGENTS.md)。

## 开发环境

| 用途 | 版本选择 |
| --- | --- |
| Go 宿主构建 | [go.mod](go.mod) 声明最低版本。[Makefile](Makefile) 和 CI 使用 Go 1.26.12，本地可用环境变量 `GOTOOLCHAIN` 覆盖 |
| 语言差分 | 本地语料对照 Go 1.27.5，上游语料按[来源版本](testdata/syntax/oracle/README.md#go-发行版语料)选择工具链 |
| 标准库参考 | 源码和 API 快照使用 Go 1.27.5，JSON 选 v1，见[外部参考](#外部参考) |
| Rust | 最低版本见 [Cargo.toml](playground/runtime-rust/Cargo.toml)，需要 Cargo、rustfmt 和 Clippy |
| TypeScript 和扩展 | 使用 Node.js 24.11 或更高版本及 npm，见 [SDK 配置](playground/runtime-typescript/package.json) |

首次完整验证前，在仓库根安装依赖和浏览器，按已提交的 manifest 准备本地测试镜像。

```bash
make deps artifacts
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
```

## 日常工作流

先运行行为所属包的目标测试，再按影响范围扩大验证。`make help` 列出常用入口。
按改动范围格式化手写源码。

```bash
make fmt
cargo fmt --all --manifest-path playground/runtime-rust/Cargo.toml
npm --prefix playground/runtime-typescript run format
```

`make fmt` 覆盖 Go、本地维护的标准库 `.mgo` 和宿主契约。语言差分语料保持原始输入。
`make lint` 同时检查依赖边界、标准库文件摘要、API 快照和生成文档。以下命令可单独验证 Go 包。

```bash
make test TEST_PACKAGES='./compiler/semantic' TEST_FLAGS='-run TestAnalyzeBuildsOrdinaryExpressionTypeFacts'
make test TEST_PACKAGES='./rpc/... ./integrations'
make race TEST_PACKAGES='./rpc/...'
make lint test build
```

`TEST_FLAGS` 替换默认 Go 测试参数，`-count=1` 跳过 Go 测试结果缓存。`make check` 串行编排
Go 检查、构建、语言差分、Rust、互操作、TypeScript、编辑器和脚本测试。
它会校验工具链身份及镜像摘要。修改生成输入后先执行[生成流程](#生成与派生物)，
仅缺少本地镜像时执行 `make artifacts`。race 和 fuzz 按改动范围单独运行。

| 测试镜像 | 使用它的目标 |
| --- | --- |
| `make runtime-execution-image` | Go 全包 test、coverage、race 和 fuzz，Rust lint 与测试，TypeScript 测试与 benchmark |
| `make runtime-stdlib-image` | Rust 标准库测试（`test-rust`、`test-interop`） |

指定 `TEST_PACKAGES` 时，Go 由实际读取镜像的测试提示准备所需文件。Rust benchmark 读取 crate 随附的示例。

| 改动范围 | 最低验证 |
| --- | --- |
| Go 实现或共享行为 | 目标测试；`make lint test build` |
| 并发、取消或资源生命周期 | 目标测试、失败清理；Go 对应包 race |
| 语言语义与共享语料 | `make test-language-oracle`，涉及跨 VM 时核对共享镜像 |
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

根 [generate.go](generate.go) 声明各项生成任务及执行顺序。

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
[标准库参考](docs/reference/README.md)。生成目录的使用与检查见 [doc 命令](USAGE.md#生成-api-文档)。
仅准备未随 Git 分发的本地镜像时使用 `make artifacts`。
仓库内三个 Rust 示例各有独立源码目录，由同一生成流程调用 [Go CLI 导出执行镜像](USAGE.md#导出执行镜像)。
改变 schema、envelope 或缓存格式时同步更新所属版本或 identity，并核对 Git 差异。

### 字节码与镜像

| 修改位置 | 生成与校验重点 |
| --- | --- |
| [指令契约](runtime/bytecode/opcode_contract.go)、[描述符](runtime/bytecode/descriptor.go)、[载荷](runtime/bytecode/payload.go) | 同步三端指令编号、签名与效果。核对求值顺序、控制流、计费与调试 PC |
| [反射原语](runtime/bytecode/intrinsic.go)、可选计算指令 | 核对子操作编号、装箱和结果类型。能力守卫与源码回退见[汇编语料](testdata/runtime/source/stdlib_asm_dispatch/main.mgo) |
| [代码区段](runtime/bytecode/sections.go) | 指令、块和操作数按版本与规范 ULEB128 u32 编码。核对宽度、计数、截断和尾随数据 |
| [包体生成器](cmd/mini-go-dev/bytecode_binary.go) | 从 Go 模型生成 Go/Rust 编解码和 TypeScript 读取表。核对 `MGB` v6 版本、区段目录、字段掩码及 nil 和空集合 |
| [JSON 生成器](cmd/mini-go-dev/bytecode_json.go) | 检查重复键、未知字段、null 与嵌套动态数据。用通用 schema 和 `encoding/json` 对照 |

外层 JSON 以规范带填充的 base64 字符串携带包体，包摘要覆盖实际编码。镜像摘要按 UTF-8 字节顺序遍历清单中的模块。
`bytecode.CanonicalJSON` 用于诊断展示，交付执行产物用 `EncodeJSON` 和 `EncodeExecutionImage`。
标签与反射字段记录在 MGB 包内按长度存储原始字节，JSON 和规范类型文本使用带填充的标准 Base64。
显示类型使用 Go 引号转义。修改格式时同时更新版本和[共享测试数据](testdata/README.md)，核对三端加载与错误处理。

### 外部参考

普通构建读取 [stdlib/src](stdlib/src/) 中的源码。API 校验使用仓库内的 [API 快照](cmd/mini-go-dev/testdata/go1.27.5.json.gz)。
使用 `go run ./cmd/mini-go-dev core-api verify -json` 查看 API 差异，空数组表示一致。
[包策略](cmd/mini-go-dev/core_api.go)区分完整 API、部分实现和 Mini-Go 扩展。
部分实现按已提供的声明、字段和方法核对，类型参数与约束必须匹配。`unsafe` 的三个布局内建函数必须齐备。

更新上游版本或适配时，先审阅[来源清单](stdlib/upstream/go1.27.5.sha256)和[适配补丁](stdlib/upstream/mini-go.patch)。
在仓库根执行同步。仅在更新参考版本或包范围时重建 API 快照。

```bash
GOTOOLCHAIN=go1.27.5 go run ./cmd/mini-go-dev stdlib-sync
GOTOOLCHAIN=go1.27.5 GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot
```

[同步命令](cmd/mini-go-dev/stdlib_sync.go)校验 Go 工具链源码的 SHA-256，按清单选择通用、小端、
无汇编和 JSON v1 等变体。它在临时目录处理构建条件和私有导入路径，再用 `git apply` 应用补丁。
发布前按[输出清单](stdlib/upstream/files.sha256)检查新增、替换和待清理的文件。遇到本地冲突时，
先把适配整理到同包的本地文件或补丁，再重试。同步会一并更新 [Go 许可证](stdlib/LICENSE_GO)。

更新完成后运行 `make fmt generate doc check`，审阅源码、快照和生成物差异。
生成器从 [Unicode 表](stdlib/src/unicode/tables.mgo)读取版本与分类范围，编译器和 Rust 共用这份数据。
上游算法由 Go 负责验证，项目测试聚焦编译器、运行时、宿主和本地适配。

## 测试组织

| 行为 | 所属位置 |
| --- | --- |
| 单个 Go 包或 Rust/TypeScript 模块 | 对应包或模块 |
| 标准库本地适配与扩展 | 源码同目录的 `*_test.mgo` |
| 根 facade API | 根目录 |
| 跨 compiler/runtime 行为 | [integrations](integrations/README.md) |
| 多后端共享输入和预期 | [testdata](testdata/README.md) |

测试断言可观察行为、wire shape、缓存不变量和资源终态。跨语言命令由 Makefile 编排；重型测试复用
Mini-Go 缓存，缓存契约和故障注入使用隔离 backend。完整测试约定见 [AGENTS.md](AGENTS.md#测试规范)。

与官方 Go 对照的原始 `.mgo` 统一放在[语言差分语料](testdata/syntax/oracle/README.md)。
`make test-language-oracle` 对有效程序逐档比较运行输出，对无效程序检查双方是否给出带位置的源码诊断。
[编译器测试](compiler/syntax_oracle_test.go)另行核对 Mini-Go 的错误码和行号。
可用 `make test-language-oracle ORACLE=valid/control_headers.mgo` 单独复验一个文件。
[循环与调用](testdata/syntax/oracle/vm/stdlib_go_language_semantics/main.mgo)和
[跨包泛型](testdata/syntax/oracle/vm/stdlib_generic_identity/main.mgo)等共享用例还会按 O0/O1/O2
生成镜像，由 Go、Rust 和 TypeScript VM 执行。
编译器测试覆盖具体化后未受影响的绑定、受影响的跨文件声明，以及缓存导入的模板约束。

### Rust 验证

`make lint-rust` 检查格式、最小/单 feature 编译和完整 Clippy；`make test-rust` 覆盖 VM、
预编译镜像 DAP、RPC、Host 和 stdlib。`make test-interop` 验证 Go/Rust RPC 与 Go provider 标准库。

局部测试可传 `RUST_TEST_FLAGS` 或直接运行 Cargo。运行时测试使用 `test-release` profile，
正式发布和 benchmark 使用 `release` profile。feature 选择见 [Rust README](playground/runtime-rust/README.md)。

### TypeScript runtime

准备好[开发环境](#开发环境)后运行 `make test-typescript`。`make build-typescript` 通过 Vite 构建 Browser/Node 入口和 Worker，同时生成类型声明。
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

`make fuzz-list` 可直接列出目标。`FUZZ_PACKAGES` 包含 `./...`、`./runtime` 或 `./runtime/...` 时，
`make fuzz` 会先校验执行镜像。首次运行或镜像过期时用 `make runtime-execution-image` 准备。
[定时工作流](.github/workflows/fuzz.yml)在 fuzz 和 race 作业中分别准备镜像。
`FUZZTIME` 按目标计费，`FUZZ_PARALLEL` 控制 worker 数。
默认全包 `make race` 分别运行常规测试和 Go fuzz 种子，每组使用原有的包测试超时。
自定义 `TEST_PACKAGES` 或 `RACE_FLAGS` 时按所选参数运行一次。
语法终止性依赖 compiler 的确定性 limits。
故障场景由行为所属测试覆盖，包括输出写入中断、RPC 断开、迟到 FFI 回复、DAP 背压和实例清理。
复验时保留原始日志和 Go fuzz 失败种子。

## 缓存与性能

CLI 缓存路径由 `MINIGO_CACHE` 配置，用户操作和自定义 backend 接入见[编译缓存](USAGE.md#编译缓存)。
磁盘后端在共享写锁内发布内容对象与 action。超出容量时优先淘汰较旧的记录，移除对象前先移除引用它的
action。覆盖已有 action 时复用其容量。中断后下次写入会重算占用。读取期间发生淘汰时，编译器将缺失对象作为 cache miss。
进程内编译缓存按代码、符号和编译元数据估算保留容量。符号和导出 JSON 在写入序列化后端时生成。

自定义 [Cache](compiler/cache/action.go) 的包编译操作接收 `CompileAction`。用 `Action.Prepare()`
冻结输入，查找、加锁和保存复用同一快照。`Inputs()` 返回独立副本，`ID()`、`Key()` 和
`MaterialJSON()` 从快照取得身份和诊断材料。`compiler.Result.Packages` 中的
[包句柄](compiler/cache/compiled_package.go)通过 `Code()` 共享冻结代码。需要修改副本时用
`Code().Copy()`、`CopyExports()` 或 `CopySymbols()`。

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
`BenchmarkCompileCacheRequests` 分别测量临时缓存和序列化缓存的冷、热及校验路径。
`BenchmarkByteSliceCopy` 测量独立字节存储、来源为字符串及重叠视图的复制，
端到端的宿主结果交付使用 `BenchmarkCallHostByteSliceResult`。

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

三端从[控制流图](runtime/bytecode/control_flow.go)、[指令效果](runtime/bytecode/effects.go)
与帧布局准备执行计划。修改局部融合、批量执行或存储表示时，按下表选择验证入口。
同一镜像在正常执行、精确轮询和调试观察下须保留相同的逻辑费用、异常 PC 和合法执行前缀。

| 改动 | 重点与验证入口 |
| --- | --- |
| 寄存器与帧复用 | 核对[存储转移](runtime/register_transfer.go)、值复制与别名、函数结束和 defer 期间的引用根。[register_locations](testdata/runtime/source/register_locations/main.mgo) 和 [typed_places](testdata/runtime/source/typed_places/main.mgo) 覆盖取址、重绑与递归 |
| 执行区间与任务交接 | [stdlib_execution_regions](testdata/runtime/source/stdlib_execution_regions/main.mgo) 覆盖多块循环与调用。`FuzzPrivateExecutionSafepoints` 交错轮询与回收，核对部分费用和分配重试 |
| 类型化读写和反射 | [stdlib_typed_views](testdata/runtime/source/stdlib_typed_views/main.mgo) 覆盖聚合位置、反射视图和动态调用。`FuzzScalarKernels` 对照通用标量语义 |
| 外部输入和调试 | `FuzzExecutionSections` 检查区段往返和失败后的目标完整性。`FuzzDebugVariables` 检查分页结果与非法请求后的暂停状态 |

### 编译优化

`build -trace-inline` 和 `run -trace-inline` 输出实际编译的调用点、决策与 HIR 成本。
观察决策时使用独立缓存，避免直接命中已有产物。用 `bytecode.WriteDisassemblyWithSymbols`
还原内联链，符号表中 `inline_sites` 的索引从 1 开始，0 表示物理帧。

- [源码内联](compiler/optimize/source_inline.go)统一判断调用资格与增长预算。O1 可展开短直线汇编内核，
  O2 扩展至带分支内核和跨包函数，可用[离线 PGO](USAGE.md#离线-pgo)提高热点预算。
  修改时核对参数求值顺序、命名返回值初始化、递归、未知回调及 defer/recover 的真实帧。
- 内联体格式由 [export.go](compiler/cache/export.go) 管理，[生成器](cmd/mini-go-dev/inline_binary.go)
  按 HIR 模型生成编解码。对照冷、热构建，检查候选新增、删除或约束变化后的缓存失效与符号映射。
- O2 的表达式复用、循环外提和标量调度依赖定义、使用、逃逸和支配关系。改写后重新计算受影响的事实。
  以除零、索引、捕获、别名和浮点求值顺序检查异常与副作用边界。
- Fixed 模式仅在初始化完成后复用已证明稳定的全局值或描述符。分别检查切片重绑和底层数据变化，
  并核对不同实例的能力策略。

## 协议维护

### RPC 实现维护

公共用法见 [RPC 指南](RPC.md)，共享输入见 [共享测试数据](testdata/README.md#事实源与派生物)。

| 变更位置 | 必查内容 |
| --- | --- |
| schema / generator | 契约 identity、类型映射、四语言 codec 和原子输出 |
| FFI / result | 接收或丢弃、取消、迟到回复和未交付资源 |
| Endpoint | 顺序、背压、租约、分片和断线终态 |
| Router / publication | 路由快照、原子替换、旧 binding 和关闭责任 |
| TypeScript RPC | Worker、provider 清理和 Browser/Node 一致性 |

错误 metadata 同时经过本地 binding、Endpoint 回包和 Worker 序列化；维护错误转换时保留 headers、trailers，
并以 context 补齐状态中未设置的组。FFI 的参数、结果与 provider 事件沿用其二进制 envelope，
原生调用 context 和 VM scope 各自归所属 owner 管理。

Endpoint 使用 `minigo.rpc.endpoint.v13`。`MGRP` v2 按消息种类编码，`MGRF` v1 承载物理分片。
`minigo.rpc.contract.v4` 的方法描述固定交付方式。Bind 确定方法槽位和生成的 `ValueTypes` 类型表，
Call 使用方法序号，schema codec 用短序号表达值类型。

MRPC 身份域为 `minigo.mrpc.contract.v5`。标量 `bytestring` 有独立类型槽，线格式复用 `ValueBytes`。
[Go 和 Mini-Go 共用编解码生成逻辑](tooling/mrpc/gen/go_codec.go)，按字段编号读写类型化字节。
`EncodedValues` 保存不可变载荷与资源位置。跨类型表时只转换类型头，动态 API 按需构造 Value。
MRPC FFI envelope 为 `minigo.mrpc.ffi/v6`，参数、结果和 provider 事件使用所属绑定的 schema。类型表、metadata、交付模式和 credit 修改需同步三端
及[共享 wire 语料](testdata/rpc/wire)。类型表计费和结果字节计费以编码大小为依据，
对象数量与值深度／元素上限分别约束元数据和动态结构。

Go 的[值编解码](rpc/value_codec.go)拥有动态与 typed 共用的 wire kind，
[raw 载荷](rpc/encoded.go)负责校验、类型头转换和资源位置映射；两者独立于 Endpoint 分帧。
公开解析入口在复制前检查消息大小，成功后持有独立字节。Go 动态解码在分配集合前预留子元素额度，
每个 map 项计入键和值。[Mini-Go 动态接口](stdlib/src/rpc/codec.mgo)复用[类型化编解码器](stdlib/src/rpc/encoded.mgo)，
在校验完整载荷后构造值树。共享语料覆盖动态解码、类型化解析与词汇表转换。

数据消息的开始顺序单调递增，完成顺序允许交错；请求 ID 在首个分片校验。
发送按需物化一个分片，控制流最多连续推进 4 次后让可发送数据前进。
接收额度由组装器转交给调用或待处理回复。Go Endpoint 在写出成功或失败回复前先发送对应的 credit 控制帧。
临时结果持有字节计费直至决策、绑定关闭、租约到期或连接清理；测试同时核对这些路径的预算归还。

### 跨后端调试输入

根生成入口使用原生 `mini-go build`，从 `testdata/debug/source/` 生成执行镜像、补丁、独立符号和源码映射。
Go、Rust 和 TypeScript 的调试测试使用同一断点预期。执行镜像校验工具链身份，调试符号校验程序 hash。
更新 compiler 或字节码后先执行 `make generate`，再运行各消费端与安装包测试。

## CI 与发布

[publish.yml](.github/workflows/publish.yml) 编排验证和发布，[changes.yml](.github/workflows/changes.yml)
决定改动范围。Go 任务在生成校验、lint 和覆盖率测试后执行 `make test-language-oracle`，该目标包含构建。
修改 CI、打包或发布脚本后运行 `make test-scripts`。

Rust crate 与 npm 包使用[同一快照版本](scripts/release-version.mjs)，格式为 `0.0.<提交数>-git.g<七位提交哈希>`。
npm 以 `git` 标签发布。打包要求完整 Git 历史和干净工作区，发布清单记录版本、提交和包校验信息。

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
打包前 esbuild 将入口与语言客户端合并到 `build/extension.js`，由编辑器提供 `vscode` 模块。
调试本地扩展时可用 `npm --prefix vscode-ext run vscode:prepublish` 单独重建入口。
根生成流程通过[语法生成器](cmd/mini-go-dev/vscode_grammar.go)从词法关键字和语义检查器的预声明对象生成
TextMate 规则。测试使用实际分词结果核对高亮，并验证语言服务器的配置更新与退出。用户配置见[扩展 README](vscode-ext/README.md)。
