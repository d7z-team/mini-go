# Go 与 CLI 使用指南

本文介绍 Go 宿主如何装配源码、编译和运行 Mini-Go，以及 CLI 的常用入口。RPC、Rust 和
Browser/Node.js 分别见 [RPC 指南](RPC.md)、[Rust 使用指南](playground/runtime-rust/USAGE.md)
和 [TypeScript 运行时](playground/runtime-typescript/README.md)。

## Go 嵌入

`minigo.Engine` 从 `workspace.SourceSet` 读取应用源码。

| API | 用途 |
| --- | --- |
| `Check` / `CheckContext` | 检查根包及依赖并返回诊断 |
| `Compile` / `CompileContext` | 编译一个或多个命名入口，得到可复用的 `runtime.Program` |
| `Run` | 编译并运行 `main`，自动关闭实例 |
| `Test` | 编译并运行 `_test.mgo` 测试 |

创建方负责关闭 Engine 和 Instance，并管理源码集合及通过 `Config.Cache` 注入的后端。
每个 Engine 同时处理一次构建。并发提交时返回 `runtime.ErrServiceBusy`，可复用编译好的 Program 创建多个实例。

### 完整嵌入示例

```go
package main

import (
	"context"
	"fmt"
	"log"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	sources, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{{
		ModulePath: "example/calc",
		Files:      []source.File{{Path: "calc.mgo", Text: "package calc\nfunc Answer() int { return 42 }\n"}},
	}})
	if err != nil {
		return err
	}
	engine, err := minigo.New(minigo.Config{Sources: sources})
	if err != nil {
		return err
	}
	defer engine.Close()

	program, checked, err := engine.Compile("example/calc",
		minigo.EntryPoint{Name: "answer", Function: "Answer"})
	if err != nil {
		return err
	}
	if !checked.OK() {
		return fmt.Errorf("compile diagnostics %v", checked.Diagnostics)
	}
	instance, err := program.Instantiate(context.Background(), runtime.InstanceOptions{})
	if err != nil {
		return err
	}
	defer instance.Close()
	result, err := instance.Call(context.Background(), "answer")
	if err != nil {
		return err
	}
	answer, ok := result.Values[0].Int64()
	if !ok {
		return fmt.Errorf("expected an integer, got %s", result.Values[0].Type())
	}
	fmt.Println(answer)
	return nil
}
```

应用源码也可以通过 `workspace.DiscoverSourceTree` 加载。额外模块使用 `minigo.NewModuleLibrary` 注册
导入前缀和 `fs.FS`。源码快照在编译期间应保持稳定，内容变化后创建新的 SourceSet。

`Config.Optimization` 的零值为 O0，CLI 默认 O1。

| 等级 | 行为 |
| --- | --- |
| O0 | 保留 HIR 降低后的控制流 |
| O1 | 常规表达式简化与短直线汇编内联 |
| O2 | 增加 CFG 优化、跨包调用点内联与标量调度；可使用离线 PGO |

`Config.CodeMode` 默认为 `compiler.CodeFixed`；接受代码补丁时使用 `compiler.CodeReloadable`，见[热更新](#热更新)。
`Config.Symbols` 生成独立调试符号。`Config.Limits` 默认每个构建图最多 512 个包、4096 个源码文件、
32 MiB 源码和 16 MiB 嵌入资源。单个源码文件最多 4 MiB，每个包最多 25,000 次泛型特化。
读取外部文件时可用 `DiscoverSourceTreeWithLimits` 或 `DiscoverIndexedSourceTreeWithLimits` 设置读入预算。
通过 `workspace.SourcePackage.Resources` 提供嵌入文件。资源路径相对于包目录，路径和内容共同参与缓存身份。

```go
workspace.SourcePackage{
	ModulePath: "example/assets",
	Files:      []source.File{{Path: "assets.mgo", Text: "package assets\n"}},
	Resources: []workspace.ResourceFile{{Path: "templates/welcome.txt", Data: []byte("hello")}},
}
```

## Program 与 Instance

`Program` 是可复用的不可变编译产物。每个 `Instance` 独立拥有全局变量、调度状态、限额和 FFI 会话。

| 调用 | 用途 |
| --- | --- |
| `Call` / `Start` | 调用显式注册的命名入口 |
| `CallEntry` / `StartEntry` | 调用 default entry |
| `CallMain` / `StartMain` | 运行 `main` |
| `Execution.Wait` | 等待一次入口执行完成 |
| `WaitScope` / `ScopeDone` | 等待入口派生的后台任务 |
| `Cancel` | 取消当前 scope |
| `PollSteps` | 由宿主手动推进执行 |

同一实例同时只能有一个前台入口。`InstanceOptions.Parallelism` 控制实例内任务的并行度。
手动推进时，`Poll` 和 `PollSteps` 无法立即取得执行权会返回 `runtime.ErrBusy`，调用方可以稍后重试。
运行中的 `Execution.Ready()` 立即可读。执行挂起时，等待该通道收到通知再轮询。执行结束后它返回 nil。
宿主提供的 `runtime.Executor` 在所有使用它的实例关闭后再关闭。

`InstanceOptions.Limits` 的零值使用服务默认值。

| 范围 | 默认值 |
| --- | --- |
| Guest 存储、VM 已计费驻留容量 | 64 MiB、128 MiB |
| 单实例 task、待处理宿主事件、每 task 调用深度 | 256、1024、512 |
| 单值边界字节、边界深度、整次 Go 结果快照 | 8 MiB、128、32 MiB |
| 保留 revision、动态类型 | 8、1024 个且总计 4 MiB |
| 每个 scope 步数、实例并行度 | 1 亿、1 |
| 命名入口和模块初始化 scope | 30 秒，覆盖入口返回后的派生工作 |

命名 scope 超时以 `execution.scope_timeout` 结束。`main` 的墙钟期限由宿主管理。使用
`instance.CallMain(ctx)`，或先调用 `instance.StartMain()` 再用 `execution.Wait(ctx)` 驱动入口。
入口仍在运行时取消 `Wait` 的 context 会请求取消执行。`WaitScope(ctx)` 的 context 只控制本次等待。
长驻服务可调整 `Limits.MaxScopeDuration` 和 `Limits.MaxSteps`。`runtime.UnlimitedScopeDuration` 和
`runtime.UnlimitedSteps` 分别解除墙钟和累计步数上限，宿主应另行管理取消与关闭。

结果在入口完成时复制为宿主快照。`Call`、`Wait`、`Result` 和调试继续 API 返回快照或结果限额错误。
成功快照可重复读取，实例关闭后仍有效。

### 共享服务预算

可通过 `runtime.NewServiceBudget(runtime.ServiceBudgetOptions{})` 限制多个 Engine 和实例的总用量。
默认允许 16 个活跃实例、2 个并发构建或镜像加载、64 个命名调用及其派生工作。
超载立即返回 `runtime.ErrServiceBusy`。`Usage()` 提供当前和峰值用量。

| 使用路径 | 传递预算 |
| --- | --- |
| `Engine.Check`、`Compile` | `Config.Budget` 覆盖构建到镜像加载，省略时使用 `Config.LoadOptions.Budget` |
| `Engine.Run`、`Test` | 默认将 Engine 预算传给实例，可用 `InstanceOptions.Budget` 覆盖 |
| `LoadExecutionImageWithOptions` | `LoadOptions.Budget` 只用于本次加载 |
| `Program.Instantiate` | 显式传入 `InstanceOptions.Budget`，Program 本身不持有服务预算 |

宿主需要长期保留结果时，调用前用 `ReserveResult(ctx, bytes)` 预留快照容量。所有结果引用释放后，
调用返回的释放函数。该额度默认共用 128 MiB，由宿主显式管理。

### 加载与关闭

`Config.LoadOptions` 和 `LoadExecutionImageWithOptions` 可配置镜像加载预算。
默认全镜像包体 64 MiB、512 个依赖，每包最多 10 万类型、10 万函数、100 万条指令，全图最多 400 万条指令。
从流读取使用 `bytecode.ReadJSONWithInputLimit`、`ReadExecutionImage` 或 `ReadProgramSymbols`，
原始输入默认限额为 64 MiB。压缩流应在压缩数据入口限流，并将解压流传给这些读取 API。

关闭实例时先停止新调用和补丁，等待相关 scope，再调用 `Shutdown`。关闭等待的 context 只限制
本次等待；超时后可以再次等待，已经开始的清理会继续。正常返回执行 guest defer，取消不保证执行
defer，也不表示未配合取消的宿主 I/O 已停止。

## 宿主能力

Go VM 在宿主进程内执行。实例隔离覆盖 VM 状态，资源计费覆盖受管存储。进程内存上限、系统调用
和宿主代码的权限仍由部署环境管理。需要操作系统级隔离时，可将执行器放在受限的独立进程中。

嵌入时，纯计算可以使用空的 `InstanceOptions`。`Engine.AvailableHostCapabilities()` 列出源码库声明的
宿主服务。配置标准 provider 或自定义 `ffi.Bridge` 时，按以下两类信息决定授权范围。

- `Program.RequiredHostCapabilities()` 列出程序的必需能力。`Instantiate` 在打开会话前核对
  `ffi.CapabilityBridge` 声明的能力，缺少任意一项就返回错误。
- `stdlib.PackageCapabilities()` 提供可选的装配提示。按 `Program.PackagePaths()` 查询时，
  `fmt` 对应 `console`，`os` 对应 `environment` 和 `filesystem`。未提供这些服务时，
  实例仍可创建，具体调用结果见[标准库](#标准库)。

CLI 的 `run` 和 `test` 合并必需能力和装配提示，包含传递依赖。启用的服务可能包括标准输入输出、
以工作目录（`-C`）为根的文件系统和宿主环境变量快照。请只直接运行可信脚本。

| 配置 | 用途 |
| --- | --- |
| `host.NewDefault` | 按 capability 装配标准 provider |
| `host.New` | 组合自定义 provider |
| `InstanceOptions.FFI` | 注入 Host 或自定义 bridge |
| `InstanceOptions.Clock` / `Entropy` | 注入时钟与熵源。熵源在实例内串行读取，读取期间其他任务可以运行。实现 `ReadContext(context.Context, []byte) (int, error)` 的熵源可响应取消，普通 `io.Reader` 需自行结束读取，实例关闭会等待它返回 |

例如，给带有 `main` 入口的程序接入宿主进程的标准流。

```go
// 另需导入 "os" 和 "github.com/d7z-team/mini-go/stdlib/host"。
bridge, err := host.NewDefault(host.DefaultOptions{
	Capabilities: []string{"console"},
	Stdin:        os.Stdin,
	Stdout:       os.Stdout,
	Stderr:       os.Stderr,
})
if err != nil {
	return err
}
defer bridge.Close()
instance, err := program.Instantiate(ctx, runtime.InstanceOptions{FFI: bridge})
if err != nil {
	return err
}
defer instance.Close()
_, err = instance.CallMain(ctx)
return err
```

按启用的能力配置 `host.DefaultOptions`。

| 能力 | 配置与默认行为 |
| --- | --- |
| `console` | `Stdin` 为 nil 时读到 EOF，`Stdout` 或 `Stderr` 为 nil 时丢弃对应输出。调用方管理这些流 |
| `filesystem` | `Directory` 指向可由 `os.OpenRoot` 打开的目录 |
| `environment` | `Environ` 为 nil 时复制宿主环境，传 `[]string{}` 提供空环境 |

两种 Host 都接受 `Limits`、`MaxSessions`、`Budget`、`Observer` 和 `Interceptors`，详见 [RPC 容量](RPC.md#容量与大文件传输)。
Go 的零值限制使用默认值，负数会使构造失败。每个实例默认允许 8 MiB 在途 FFI 字节。
请求按路由的 UTF-8 字节数和载荷长度计费，回复也占用同一额度，直到实例接收或丢弃回复。
用 `ffi.NewMux` 组合能力时按精确路由转发具名调用。

Instance 只拥有自己打开的 FFI 会话。创建方先关闭各实例，再关闭共享 Host。
`host.New` 接管每个非空的 `Provider.Close`，构造失败或 Host 关闭时按注册的逆序调用。
可能阻塞的 provider 应响应调用取消。

## 热更新

初版与候选 Program 都使用 `Config.CodeMode: compiler.CodeReloadable`，或通过 CLI 的
`-code-mode reloadable` 构建。先编译完整的新 Program，再准备并提交补丁：

```go
plan, err := instance.PreparePatch(ctx, nextProgram)
if err != nil {
	return err
}
defer plan.Close()
if _, err := instance.ApplyPatch(plan); err != nil {
	return err
}
program = nextProgram
```

准备阶段会以 `type_shape_changed` 拒绝已有命名结构的字段变更，当前程序可继续运行。提交须在安全点进行，且基准版本保持不变。
执行版本在启动时确定，同一次执行中的调用帧、后续命名调用、defer 和闭包都沿用该版本。
新执行使用新版本。标识和类型均相同的全局变量保留原值，新增或类型变化的变量使用新存储。
`ComparePrograms` 和 `plan.Inspect` 可查看候选差异，`RevisionRetention` 和 `RevisionRoots` 可诊断旧版本的引用。RPC provider 替换见 [RPC 服务替换与关闭](RPC.md#服务替换与关闭)。

## CLI

安装后直接使用 `mini-go`。在仓库中也可运行 `go run ./cmd/mini-go -C <应用目录> <子命令>`。

```bash
mini-go check ./...
mini-go run .
mini-go run main.mgo helper.mgo
mini-go test ./...
mini-go fmt file.mgo
```

`-C` 在解析子命令前切换工作目录。目录模式使用该目录作为源码根，`-module` 设置逻辑前缀。
`.` 选择根包，`./...` 选择包树。显式 `.mgo` 文件必须位于同一目录，`fmt` 也接受 `.mrpc`。

`run` 和 `test` 支持 `-O=0|1|2`、`-symbols`。`run -max-steps=0` 使用默认预算，`-max-steps=-1`
解除累计步数限制。`build`、`run`、`check` 和 `test` 可重复 `-source import/path=directory`。
`run` 可通过 `-max-guest-bytes`、`-max-resident-bytes`、`-max-boundary-bytes`、
`-max-artifact-bytes` 和 `-max-scope-duration` 调整预算。`-timeout` 设置 main 的墙钟期限，
`-shutdown-timeout` 设置整个关闭过程的等待期限，默认 30 秒。

`test` 接受目录包模式。`-run` 和 `-skip` 用正则表达式选择与排除测试，`-count N` 用独立实例
重复执行 N 次。可多次传入 `-changed-file`，按工作目录相对路径筛选受影响的包，并与命令指定的包取交集。

```bash
mini-go -C ./app run -module app -source company/rules=../rules .
mini-go -C ./app check -source company/rules=../rules ./...
mini-go -C ./app test -run '^TestParse' -count 2 -changed-file parser/value.mgo ./...
```

### 生成 API 文档

`doc` 默认选择 `./...`，支持目录选择器、标准库包名和代表完整公开标准库的 `std`。
`-tag` 可重复传入。依赖包参与类型检查，只有选中的包生成页面。

```bash
mini-go doc -module example -out docs/api ./...
mini-go doc -module example -out docs/api -check ./...
mini-go doc -out docs/std fmt io
```

`-out` 默认为 `docs/reference`。请使用专用目录，重新生成时目录内的旧生成页会一起更新或清理。
遇到手写文件或符号链接时命令会报错并保留原目录。`-check` 只检查差异，内容过期时返回非零状态。

## 手写 VM 汇编

同一份镜像包含计算指令和源码回退。可复用的内核写成 `asm func`，一次性计算使用带 `yield` 的表达式。以下函数返回首个匹配字节的位置。

```go
import "vm/asm"

asm func find(s string, key byte) int {
    i := find_byte s, 0, len(s), key
    return i
}

func Index(s string, key byte) int {
    if len(s) <= 4096 && asm.Has(find) {
        return find(s, key)
    }
    for i := 0; i < len(s); i++ {
        if s[i] == key {
            return i
        }
    }
    return -1
}
```

`asm.Has(find)` 查询该函数及其调用的内核所需的全部指令。`asm.Has("find_byte", "sha256_compress")`
要求这两条指令都可用，`asm.Has(asm.Compute)` 查询整个计算组。`asm { … } else { … }` 按汇编体所需的指令选择分支。
Go 嵌入方用 `bytecode.ParseExtensions` 将助记符转为集合，通过 `runtime.LoadOptions.DisabledExtensions` 设置 Program 策略，
通过 `runtime.InstanceOptions.DisabledExtensions` 设置实例策略。查询结果取后端实际实现与两级策略的交集，热补丁保留实例策略。

## 导出执行镜像

在开发机或 CI 上使用匹配 SDK 版本的原生 Go CLI。要向 Rust、Node.js 或浏览器交付命令行程序，可运行
`mini-go build -o program.json main.mgo`。对带有 `main` 的根包，省略 `-entry` 时生成名为
`default` 的入口。库函数可用可重复的 `-entry 名称=函数` 显式导出。
入口按包级函数名解析，同名类型方法通过实例的方法调用使用。

在本仓库根目录运行以下示例，会把调试文件写到指定目录，入口 `default` 返回 42。

```sh
mini-go -C testdata/debug/source build -module sample -entry default=Answer \
  -o /tmp/mini-go-demo/image.json -symbols-out /tmp/mini-go-demo/symbols.json \
  -sources-out /tmp/mini-go-demo/sources.json .
```

`-o` 是执行镜像输出文件，`-symbols-out` 可选，包含与镜像 hash 匹配的断点与栈映射。
`-sources-out` 可选，包含本次构建所选文件的源码全文，以 `mini-go://模块路径/文件路径` 为键。
例如调试上述入口时可使用 `mini-go://sample/main.mgo`。路径相对 `-C` 解析。
`build` 接受与 `run` 相同的模块、额外源码映射、tag 和优化级别。源码检查通过后才写入指定文件。
`-code-mode fixed` 为默认值，代码与模块集合在实例生命周期内固定；`reloadable` 用于接受代码补丁的实例。
代码模式与 `-O 0/1/2` 正交，Fixed 仍允许修改变量和集合。Go 的 `Config`、`compiler.Options` 和
`compiler.Request` 共用 `CodeMode`；DAP launch 可用 `codeMode` 选择同样的模式。
每个输出必须指向不同路径，现有输出须为普通文件。可通过符号链接目录指定输出，路径检查会解析该目录。
部署时按版本成组切换镜像和符号。升级工具链时从源码重新构建，回滚时恢复原 SDK 与同批产物。

Go 嵌入方可直接调用 `(*compiler.Compiler).PrepareContext`，检查 `Checked.OK()`，然后分别用
`bytecode.EncodeExecutionImage` 和 `bytecode.EncodeProgramSymbols` 编码结果。

Rust 的 `Program::load` 和 TypeScript 的 `createRuntime` 加载构建好的镜像。离线浏览器应用应随应用交付这些镜像。
Rust stdio 调试器通过 `mini-go-tools dap` 加载镜像、可选符号与源码映射。

## 离线 PGO

`run -profile-out` 附加符号并采样 guest 源码位置，`build/run/test -pgo` 显式读取采样结果。
O2 为热点调用点增加有界内联预算，profile 的规范化摘要参与编译缓存身份。
`-pgo` 文件为单个 JSON 对象，CLI 文件上限为 16 MiB。

```sh
mini-go run -O 2 -profile-out /tmp/guest-profile.json main.mgo
mini-go build -O 2 -pgo /tmp/guest-profile.json -o program.json main.mgo
```

Go 嵌入方可将 `Execution.GuestProfile()` 的 JSON 解码为 `compiler.Profile`，传入 `Config.Profile`、
`compiler.Options.Profile` 或 `compiler.Request.Profile`。采样时为 Program 附加本次构建的符号。
反馈按模块、函数与源码位置合并，跨 revision 的 PC 和采样顺序不参与身份。

## 编译缓存

CLI 默认使用系统临时目录下的 `mini-go/cache`，可用 `MINIGO_CACHE` 指定绝对路径。
磁盘默认保留至多 2 GiB 的 action 和 object 数据，可用 `MINIGO_CACHE_MAX_BYTES` 调整。

Go 嵌入默认使用编译会话内的临时缓存，最多 128 项、64 MiB。用 `Config.TransientCache` 调整容量。
需要跨会话复用时，通过 `Config.Cache` 注入后端，例如 `cache.NewDiskBackendWithLimit`。
直接使用 compiler API 时，`Request.Cache` 接收 `compiler/cache.Cache`，可用 `cache.New(backend)`
或 `cache.NewTransient(config)` 创建。

用 `MINIGO_DEBUG=cachetrace=1` 追踪缓存命中，用 `MINIGO_DEBUG=cachehash=1,cacheverify=1` 核对身份与内容。
CLI 支持查看、校验和清理磁盘缓存。

```bash
mini-go cache inspect
mini-go cache verify
mini-go cache clean
```

缓存诊断与性能测量见[开发指南](DEVELOPMENT.md#缓存与性能)。

## 编辑器与调试

[VS Code 扩展](vscode-ext/README.md)通过 `mini-go lsp` 提供诊断、补全、导航、重命名和格式化；
DAP 提供启动、断点、暂停、单步、调用栈和变量。源码调试需要与 Program 匹配的独立符号。

调试器按 Go 转义规则显示字符串。Go 的调试事件与 `ProjectExecutionError` 使用 `runtime.DebugString`
保留原始字节。JSON 对有效 UTF-8 使用字符串，对其余内容使用 `{"bytes":"..."}`，其中为标准 Base64。

语言服务可直接使用 `compiler/language` 和 `compiler/service.Session`。

## Go 源码语义

源码文件使用 UTF-8。字符串和结构体标签按字节保存，`"\xff"` 的长度为 1。
对非法 UTF-8 字节做 `range` 时，每个坏字节产生一个 U+FFFD。
Go 宿主用 `runtime.HostString` 和 `HostValue.StringValue()` 传递原始字符串字节。
将切片 `s` 转成 `[N]T` 会复制前 N 个元素，`(*[N]T)(s)` 与切片共享存储。
两种转换都要求 `len(s) >= N`。长度不足时，即使容量足够也会引发可由 `recover` 捕获的 panic。

`for` 和 `range` 用 `:=` 声明的循环变量按 Go 1.22 的规则逐轮绑定，使用 `=` 时沿用已有变量。
Mini-Go 支持整数和函数 `range`。可用语法还包括
泛型别名、`new(表达式)`、泛型方法和提升字段初始化。函数迭代器应在返回前完成
对 `yield` 的调用，并在 `yield` 返回 false 后停止。循环体的 `defer` 归属外围源码函数。

`goto` 可以跳到同一块或外层块的标签。跳转不能让新变量进入作用域。
[标签示例](testdata/syntax/oracle/valid/branch_labels.mgo)展示了跳出内层块、带标签的 `fallthrough` 和空白标签。

泛型类型的身份由定义包、声明和具体类型实参确定。多个包独立实例化同一类型时，能跨包传值、
进行接口断言，并共享反射和接口键 map 使用的类型身份。
匿名结构中的未导出字段保留声明包身份。可确定的类型实参在源码检查时验证约束，包括未调用的泛型函数体。
反射名称保留类型实参的身份。例如 `type Err = error` 时，`Box[Err]` 和 `Box[error]` 是同一类型，
而 `Box[interface{ Error() string }]` 是另一类型。可直接运行[泛型名称示例](testdata/syntax/oracle/valid/generic_names.mgo)对照结果。

[`unsafe`](docs/reference/packages/unsafe.md) 提供 `Sizeof`、`Alignof` 和 `Offsetof`，返回以字节为单位的
`uintptr`。三端与 `reflect` 共享 64 位逻辑布局，指针占 8 字节，字符串和接口占 16 字节，切片占 24 字节。
查询只检查表达式的静态类型，不执行实参，也不访问宿主地址。固定布局的结果可用于常量和数组长度。
布局依赖类型参数时，在实例化后确定结果。

```go
type Header struct {
	Tag byte
	ID  uint32
}

var h *Header
const offset = unsafe.Offsetof(h.ID) // 4
var buf [unsafe.Sizeof(*h)]byte      // 8
```

`Offsetof` 相对于选择器的直接接收者计算偏移。提升字段的路径可以经过嵌入值，经过嵌入指针时需显式选择指针字段。

迁移时通过 `.mgo` 源码和逻辑模块映射提供包，并核对实际使用的标准库 API 与宿主能力。
默认导入名来自依赖的 `package` 声明，例如 `import "math/rand/v2"` 后使用 `rand.Int()`。
平台文件的选择由提供源码的宿主负责。使用要求见 [CLI](#cli)。

## 标准库

Mini-Go 的语言、Unicode 数据与标准库版本独立于宿主 Go。标准库选用 [Go 1.27.5 源码](stdlib/upstream/go1.27.5.sha256)，
针对 VM 和宿主服务提供适配。可导入的包、声明和扩展见[标准库参考](docs/reference/README.md)。

| 使用场景 | 实例内的行为 |
| --- | --- |
| 格式化与控制台 | `fmt.Sprintf` 和显式传入的 Reader、Writer 可独立使用。`fmt.Print` 和 `fmt.Scan` 使用 `console`。内建 `print`、`println` 忽略写入错误，需要处理错误时用 `fmt` |
| 文件与环境 | `os` 使用实例的文件系统和环境。缺少环境服务时，`os.LookupEnv` 返回空字符串和 `false` |
| 网络 | `net` 提供 `Addr`、`Conn` 接口与内存连接 `net.Pipe` |
| 时间与编码 | `time.Local` 默认采用 UTC。`encoding/json` 使用 Go 的 v1 语义 |
| 反射 | `reflect.Value.Pointer` 和 `fmt` 的 `%p` 使用实例内的标识。nil 对应零，切片按起点标识。该值不能用于访问宿主内存 |

[`reflect.Value.Bytes`](docs/reference/packages/reflect.md) 返回共享存储的视图，适用于元素种类为 `Uint8` 的切片和可寻址数组。

文件路径和环境值通过 [MRPC 字节串](RPC.md#契约与生成) 传递。内存文件系统逐段解析相对路径，
Unix 上的受限根由 `os.Root` 解析。改名或删除后，打开的句柄仍指向原文件。
内存目录按名称的字节序读取。`File.ReadDir` 从上次返回的最后一个名称之后继续，已读项被删除也不会跳过下一项。
自定义 `Filesystem` 负责 `MkdirAll` 和 `RemoveAll` 的递归授权与工作量限制。
`RemoveAll("")` 直接成功，删除根或末段为 `.`、`..` 的路径会返回路径错误。

缺少控制台或文件系统服务时，`fmt.Print` 或 `os.Open` 返回的错误可用
`errors.Is(err, errors.ErrUnsupported)` 判断。
