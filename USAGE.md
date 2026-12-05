# Go 与 CLI 使用指南

本文介绍 Go 宿主如何装配源码、编译和运行 Mini-Go，以及 CLI 的常用入口。RPC、Rust 和
Browser/Node.js 分别见 [RPC 指南](RPC.md)、[Rust 使用指南](playground/runtime-rust/USAGE.md)
和 [TypeScript 运行时](playground/runtime-typescript/README.md)。

## Go 嵌入

`minigo.Engine` 使用 `workspace.SourceSet` 作为应用源码。常用 API 如下：

| API | 用途 |
| --- | --- |
| `Check` / `CheckContext` | 检查根包及依赖并返回诊断 |
| `Compile` / `CompileContext` | 编译一个或多个命名入口，得到可复用的 `runtime.Program` |
| `Run` | 编译并运行 `main`，自动关闭实例 |
| `Test` | 编译并运行 `_test.mgo` 测试 |

Engine 和 Instance 由创建方关闭；Program 是可复用的不可变编译产物。源码集合和通过 `Config.Cache`
注入的缓存 backend 仍由创建方管理。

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
	sources, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{{
		ModulePath: "example/calc",
		Files:      []source.File{{Path: "calc.mgo", Text: "package calc\nfunc Answer() int { return 42 }\n"}},
	}})
	if err != nil {
		log.Fatal(err)
	}
	engine, err := minigo.New(minigo.Config{Sources: sources})
	if err != nil {
		log.Fatal(err)
	}
	defer engine.Close()

	program, checked, err := engine.Compile("example/calc",
		minigo.EntryPoint{Name: "answer", Function: "Answer"})
	if err != nil || !checked.OK() {
		log.Fatalf("compile: %v; diagnostics: %v", err, checked.Diagnostics)
	}
	instance, err := program.Instantiate(context.Background(), runtime.InstanceOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer instance.Close()
	result, err := instance.Call(context.Background(), "answer")
	if err != nil {
		log.Fatal(err)
	}
	answer, _ := result.Values[0].Int64()
	fmt.Println(answer)
}
```

应用源码也可以通过 `workspace.DiscoverSourceTree` 加载。额外模块使用 `NewModuleLibrary` 注册
导入前缀和 `fs.FS`。源码快照在编译期间应保持稳定，内容变化后创建新的 SourceSet。

`Config.Optimization` 支持以下等级，Go API 零值为 O0，CLI 默认 O1：

| 等级 | 行为 |
| --- | --- |
| O0 | 保留 HIR 降低后的控制流 |
| O1 | 常规表达式简化与短直线汇编内联 |
| O2 | 增加 CFG 优化、跨包调用点内联与标量调度；可使用离线 PGO |

`Config.CodeMode` 默认为 `compiler.CodeFixed`；接受代码补丁时使用 `compiler.CodeReloadable`，见[热更新](#热更新)。
`Config.Symbols` 生成独立调试符号；`Config.Limits` 限制源码、诊断和泛型实例化等资源。
`workspace.SourcePackage.Resources` 可提供 embed 文件，
资源路径相对于 package，并参与缓存身份：

```go
workspace.SourcePackage{
	ModulePath: "example/assets",
	Files:      []source.File{{Path: "assets.mgo", Text: "package assets\n"}},
	Resources: []workspace.ResourceFile{{Path: "templates/welcome.txt", Data: []byte("hello")}},
}
```

## Program 与 Instance

`Program` 可以实例化多次；每个 `Instance` 独立拥有全局变量、调度状态、限额和 FFI session。

| 调用 | 用途 |
| --- | --- |
| `Call` / `Start` | 调用显式注册的命名入口 |
| `CallEntry` / `StartEntry` | 调用 default entry |
| `CallMain` / `StartMain` | 运行 `main` |
| `Execution.Wait` | 等待一次入口执行完成 |
| `WaitScope` / `ScopeDone` | 等待入口派生的后台任务 |
| `Cancel` | 取消当前 scope |
| `PollSteps` | 由宿主手动推进执行 |

执行由其他 owner 推进时会返回 `runtime.ErrBusy`，调用方应稍后重试。`Execution.Ready` 可用于
观察异步唤醒；`InstanceOptions.Parallelism` 控制实例内并发 guest task。宿主提供的
`runtime.Executor` 在所有使用它的实例关闭后再关闭。

`InstanceOptions.Limits` 控制步数、任务、调用、动态类型和 guest 存储等资源；零值使用默认值。
`minigo.UnlimitedSteps` 只解除累计步数限制，取消和其他限额仍然生效。`ScopeStats`、
`RuntimeStats` 和 guest profile 用于诊断，指标口径见[开发指南的缓存与性能](DEVELOPMENT.md#缓存与性能)。

关闭实例时先停止新调用和补丁，等待相关 scope，再调用 `Shutdown`。关闭等待的 context 只限制
本次等待；超时后可以再次等待，已经开始的清理会继续。正常返回执行 guest defer，取消不保证执行
defer，也不表示未配合取消的宿主 I/O 已停止。

## 宿主能力

纯计算可以使用空的 `InstanceOptions`。需要 console、文件系统或环境等能力时，使用标准 provider
或自定义 `ffi.Bridge`：

| 配置 | 用途 |
| --- | --- |
| `host.NewDefault` | 按 capability 装配标准 provider |
| `host.New` | 组合自定义 provider |
| `InstanceOptions.FFI` | 注入 Host 或自定义 bridge |
| `InstanceOptions.Clock` / `Entropy` | 注入时钟与熵源。熵源在实例内串行读取，读取期间其他任务可以运行。实现 `ReadContext(context.Context, []byte) (int, error)` 的熵源可响应取消，普通 `io.Reader` 需自行结束读取，实例关闭会等待它返回 |

`Engine.AvailableHostCapabilities` 列出可装配能力，`Program.RequiredHostCapabilities` 列出程序
要求。缺少能力会返回 unsupported；可能阻塞的 provider 应响应调用取消。

```go
// import host "github.com/d7z-team/mini-go/stdlib/host"
host, err := host.NewDefault(host.DefaultOptions{Capabilities: []string{"console"}})
if err != nil {
	return err
}
defer host.Close()
instance, err := program.Instantiate(ctx, runtime.InstanceOptions{FFI: host})
if err != nil {
	return err
}
defer instance.Close()
_, err = instance.CallMain(ctx)
return err
```

Instance 只拥有自己打开的 FFI session，共享 Host 仍由创建者关闭。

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

准备阶段会以 `type_shape_changed` 拒绝已有命名结构的字段变更，当前程序可继续运行。提交要求安全点和
未变化的基准 revision。每个 execution 在开始时固定其
revision；已有帧、后续命名调用、defer 和闭包都使用该 revision，补丁提交后新 execution 使用新
revision。相同 ID 且类型相同的 global 保持状态，新增或类型变化的 global 使用新存储。`ComparePrograms`
和 `plan.Inspect` 可用于查看候选差异；旧 revision 的引用可用 `RevisionRetention` 和
`RevisionRoots` 诊断。RPC provider 替换见 [RPC 服务替换与关闭](RPC.md#服务替换与关闭)。

## CLI

安装后的命令可以直接使用；仓库中可运行 `go run ./cmd/mini-go -C <应用目录> <子命令>`：

```bash
mini-go check ./...
mini-go run .
mini-go run main.mgo helper.mgo
mini-go test ./...
mini-go fmt file.mgo
```

`-C` 在解析子命令前切换工作目录。目录模式使用该目录作为源码根，`-module` 设置逻辑前缀；`.`
选择根包，`./...` 选择包树。显式 `.mgo` 文件必须位于同一目录，`fmt` 也接受 `.mrpc`。

`run` 和 `test` 支持 `-O=0|1|2`、`-symbols`；`run -max-steps=0` 使用默认预算，`-max-steps=-1`
解除累计步数限制。`build`、`run`、`check` 和 `test` 可重复 `-source import/path=directory`。

```bash
mini-go -C ./app run -module app -source company/rules=../rules .
mini-go -C ./app check -source company/rules=../rules ./...
```

### 手写 VM 汇编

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

### 导出执行镜像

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
程序化语言分析使用 `compiler/language` 或 `compiler/service.Session`。
底层 `compiler.Compile` 的 `Result.Packages` 返回不可变包句柄：`Code()` 取得冻结代码，
`CopyExports()`、`CopySymbols()` 和 `Code().Copy()` 取得独立的可变副本。

Rust 的 `Program::load` 和 TypeScript 的 `createRuntime` 加载构建好的镜像。离线浏览器应用应随应用交付这些镜像。
Rust stdio 调试器通过 `mini-go-tools dap` 加载镜像、可选符号与源码映射。

### 离线 PGO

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

编译缓存默认使用 Mini-Go 缓存目录，`MINIGO_CACHE` 可指定绝对路径；Go 嵌入方可通过 `Config.Cache`
注入 `compiler/cache.Backend`。直接使用 compiler API 时，`Request.Cache` 接收 `compiler/cache.Cache`，
可使用 `cache.New(backend)` 或 `cache.NewTransient(config)`。自定义 `Cache` 实现接收 `CompileAction`：
调用方先配置 `Action`，再用 `Prepare()` 冻结输入；同一轮查找、加锁和保存复用该快照。
`Inputs()` 返回独立副本，`ID()` 和 `Key()` 复用已准备的身份，`MaterialJSON()` 交付同一快照的诊断材料。CLI 提供：

```bash
mini-go cache inspect
mini-go cache verify
mini-go cache clean
```

缓存诊断和维护流程见[开发指南](DEVELOPMENT.md#缓存诊断)。

## 编辑器与调试

[VS Code 扩展](vscode-ext/README.md)通过 `mini-go lsp` 提供诊断、补全、导航、重命名和格式化；
DAP 提供启动、断点、暂停、单步、调用栈和变量。源码调试需要与 Program 匹配的独立符号。

语言服务可直接使用 `compiler/language` 和 `compiler/service.Session`。

## 标准库

Mini-Go 的语言版本、Unicode 和标准库支持范围独立于宿主 Go；标准库 API 与行为以
[生成参考](docs/reference/README.md)为准，
需要宿主资源的包通过 capability 注入，默认 Local 时区为 UTC。
