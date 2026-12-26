# Go 与 CLI 使用指南

从[完整嵌入示例](#完整嵌入示例)或 [CLI](#cli) 开始。跨进程调用见 [RPC 指南](RPC.md)，其他执行端见 [Rust](playground/runtime-rust/USAGE.md) 和 [TypeScript](playground/runtime-typescript/README.md)。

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

### 源码与编译选项

从磁盘加载时，将 `Directory.Sources` 传给 `Config.Sources`。磁盘内容变化后重新加载。

| 输入 | 选择方式 |
| --- | --- |
| 目录快照 | `workspace.LoadSources` 按读入预算保存源码和 `//go:embed` 匹配的资源 |
| 可信本地目录 | `workspace.IndexSources` 根据[构建目标与入口](compiler/workspace/directory.go)按需读取，使用期间保持文件系统不变 |
| 内存包 | 用 `SourcePackage.Resources` 提供嵌入文件，路径相对于包目录，例如 [config.json](examples/embed/config.mgo) |
| 指定文件 | `workspace.NewExplicitSourceSet` 接受同一目录下的文件名，忽略构建标签。嵌入这些文件时使用传入的源码 |

连续编辑时，将上次返回的视图传给 [`workspace.Overlay`](compiler/workspace/overlay.go)。`SourceChange.Path` 相对于所属源码根，父包的 `//go:embed` 也能读到编辑后的内容。

`Config.Limits` 默认限制每个构建图最多 512 个包、4096 个文件、32 MiB 源码、16 MiB 嵌入资源，单个源码文件最多 4 MiB。
CLI、LSP 和 DAP 使用 `compiler.LocalLimits()` 放开这些容量限制。两种策略都限制语法深度、解析工作量与每包泛型特化次数（默认 25,000 次）。

自行构造的源码集合有独立的读入预算。要采用相同的限额，可将 `config.Limits.WorkspaceLimits()` 传给 `workspace.DiscoverSourceTreeWithLimits` 或 `workspace.DiscoverIndexedSourceTreeWithLimits`。
`Config.Libraries` 挂载时使用引擎的构建目标和限额。

`Config.Optimization` 零值为 O0，CLI 默认 O1。O2 启用跨包内联并支持[离线 PGO](#离线-pgo)。编译缓存按优化级别隔离。
`Config.CodeMode` 默认为 `compiler.CodeFixed`，[热更新](#热更新)用 `compiler.CodeReloadable`。`Config.Symbols` 生成独立调试符号。

### 标准库与第三方扩展

纯源码扩展用 [`minigo.NewLibrarySet`](library.go) 组合后传给 `Config.Libraries`。每个库使用唯一 ID。
库按需读取文件，使用期间保持文件系统不变。

- `NewStandardLibrary(id, fsys)` 按目录向标准包追加文件，例如 `strings/extra.mgo`。可再传入整棵源码树需要的宿主能力。
- `NewModuleLibrary(id, modulePath, fsys)` 将目录挂到导入前缀下。普通包只能有一个来源。
- `lib.WithRequirements` 按完整导入路径追加[必需能力](#宿主能力)，返回新的 Library。要求作用于合并后的整个包。

[`extension.Set`](extension/extension.go) 可独立装配源码、[库指令](#依赖库指令)和宿主服务。
多个实例可共享只读指令集，并[分别创建 Host](integrations/extension_test.go)。

以下函数运行逻辑路径为 `app` 的主包。它在[完整示例](#完整嵌入示例)的基础上导入 `os`、Mini-Go 的 `extension` 和 `stdlib/host`。
扩展的定义与调用见 [Greeter](RPC.md#发布为-go-扩展)。

```go
func runApp(ctx context.Context, sources workspace.SourceSet, extensions extension.Set) error {
	libraries, err := extensions.Libraries()
	if err != nil {
		return err
	}
	engine, err := minigo.New(minigo.Config{Sources: sources, Libraries: libraries})
	if err != nil {
		return err
	}
	defer engine.Close()

	instructions, err := extensions.Instructions()
	if err != nil {
		return err
	}
	bridge, err := extensions.NewHost(host.DefaultOptions{
		Capabilities: []string{"console"},
		Stdout:       os.Stdout,
	})
	if err != nil {
		return err
	}
	defer bridge.Close()
	_, checked, err := engine.Run(ctx, "app", runtime.InstanceOptions{
		FFI: bridge, Instructions: instructions,
	})
	if err != nil {
		return err
	}
	if !checked.OK() {
		return fmt.Errorf("compile diagnostics %v", checked.Diagnostics)
	}
	return nil
}
```

## Program 与 Instance

`Program` 是可复用的不可变编译产物。每个 `Instance` 独立拥有全局变量、调度状态、限额和 FFI 会话。
一次入口调用及其派生工作组成一个 scope。`Call` 等待入口结果。需要取消、手动推进或等待后台任务时，用 `Start` 取得 `Execution`。

| 调用 | 用途 |
| --- | --- |
| `Instance.Call` / `Start` | 调用命名入口 |
| `Instance.CallEntry` / `StartEntry` | 调用默认入口 |
| `Instance.CallMain` / `StartMain` | 运行 `main`，在 `main` 结束时停止其他任务并关闭实例 |
| `Execution.Wait(ctx)` | 推进执行并等待入口结果。入口运行时取消 ctx 会请求取消执行 |
| `Execution.WaitScope(ctx)` / `ScopeDone()` | 等待整个 scope 结束。取消 ctx 只结束本次等待 |
| `Execution.Cancel` | 取消整个 scope |

同一实例同时只能有一个前台入口。`InstanceOptions.Parallelism` 控制实例内任务的并行度，默认为 1。
宿主提供的 `runtime.Executor` 在所有使用它的实例关闭后再关闭。

接入事件循环时，`Execution.PollSteps(n)` 最多推进实例 `n` 个逻辑步，交出执行权时返回已执行步数。
`Poll` 和 `PollSteps` 返回 `runtime.ErrBusy` 表示本次未推进，可稍后重试。
`Execution.Ready()` 在 Running 时立即可读，在 Pending 时等待唤醒，其他状态返回 nil。

`InstanceOptions.Limits` 的零值使用[默认限额](runtime/limits.go)。

| 范围 | 默认值 |
| --- | --- |
| Guest 存储、VM 已计费驻留容量 | 64 MiB、128 MiB |
| 单实例 task、待处理宿主事件、每 task 调用深度 | 256、1024、512 |
| 单值边界字节、边界深度、整次 Go 结果快照 | 8 MiB、128、32 MiB |
| 保留 revision、动态类型 | 8、1024 个且总计 4 MiB |
| 每个 scope 的累计步数 | 1 亿 |
| 命名入口和模块初始化 scope | 30 秒，覆盖入口返回后的派生工作 |

`MaxGuestBytes` 限制已占用和已预留的逻辑存储总量。`instance.RuntimeStats(ctx)` 分别用
`OccupiedGuestBytes` 和 `ReservedGuestBytes` 报告这两项，`TotalGuestAllocatedBytes` 表示累计分配量。

命名 scope 超时以 `execution.scope_timeout` 结束。`main` 的墙钟期限由宿主管理。
长驻服务可调整 `Limits.MaxScopeDuration` 和 `Limits.MaxSteps`。`runtime.UnlimitedScopeDuration` 和
`runtime.UnlimitedSteps` 分别解除墙钟和累计步数上限，宿主应另行管理取消与关闭。

入口完成时生成宿主快照，超限时返回结果限额错误。实例关闭后快照仍有效。重复调用 `Wait` 或 `Result` 会得到独立的结果切片。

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

`Config.LoadOptions` 和 `LoadExecutionImageWithOptions` 可配置[镜像加载预算](runtime/load_options.go)。
默认包体合计最多 64 MiB、512 个依赖，每包最多 10 万类型、10 万函数、100 万条指令，全图最多 400 万条指令。
`run`、`test` 和 DAP 会按本次编译的镜像大小和依赖数设置加载额度，显式设置的上限优先。
从流读取[镜像、符号或单包](#导出执行镜像)时，原始输入默认限额为 64 MiB。压缩流应在压缩数据入口限流，再将解压流传给读取 API。

需要让后台工作自然结束时，先停止提交新调用和补丁，等入口完成后用 `Execution.WaitScope(ctx)` 等待派生任务。
`Instance.Shutdown(ctx)` 会停止接收新工作、取消仍在运行的 scope 并等待清理。超时只结束本次等待，可再次调用。
取消时 guest 的 defer 可能不会执行，未响应取消的宿主 I/O 仍可能阻塞关闭。

## 宿主能力

Go VM 在宿主进程内执行。实例隔离覆盖 VM 状态，计费覆盖受管存储。进程内存、系统调用与宿主权限由部署环境管理。
运行不可信代码时，应在受限的独立进程中隔离执行端。

CLI 按程序及其依赖启用本地时钟、标准流、以工作目录（`-C`）为根的文件系统、环境快照和 [Unix 本地命令](#外部命令)。
**请只用 CLI 运行可信的脚本、测试和调试目标。**

Go 嵌入时，纯计算可使用空的 `InstanceOptions`。`Engine.AvailableHostCapabilities()` 列出源码库声明的能力。

- `Program.RequiredHostCapabilities()` 列出必需能力。`Instantiate` 在打开会话前核对 `ffi.CapabilityBridge`，缺少任意一项就返回错误。
- `stdlib.PackageCapabilities()` 返回标准包到可选能力的映射。可用 `Program.PackagePaths()` 筛选，服务缺失时的行为见[标准库](#标准库)。

将 `host.NewDefault`、`host.New` 创建的宿主或自定义 `ffi.Bridge` 传给 `InstanceOptions.FFI`。
例如，给 `main` 入口接入宿主进程的标准流。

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

用 `host.DefaultOptions.Capabilities` 选择本地标准服务，`Providers` 追加自定义服务，`Exec` 单独启用进程服务。Host 只声明本地服务提供的能力。
仅当本地绑定返回 `unimplemented` 时，`host.New` 和 `host.NewDefault` 才尝试 `Fallback`。已绑定的调用失败时，错误直接返回调用方。

省略 `FallbackContracts` 时，Go 宿主允许时钟和进程以外的服务回退。显式设置后，仅允许列表中精确匹配的契约方法回退，空列表禁用回退。
下面的配置允许远端授时和进程服务。若还需要其他业务服务，请一并列出其生成契约。

```go
bridge, err := host.New(host.Options{
	Fallback:          endpoint,
	FallbackContracts: []rpc.Contract{clock.ClockContract(), exechost.ProcessContract()},
})
if err != nil {
	return err
}
defer bridge.Close()
```

| 能力 | 配置与默认行为 |
| --- | --- |
| `clock` | 加入 `Capabilities` 启用本机授时，见[实例时钟](#实例时钟) |
| `console` | `Stdin` 为 nil 时读到 EOF，`Stdout` 或 `Stderr` 为 nil 时丢弃对应输出。调用方管理这些流 |
| `filesystem` | `Directory` 指向可由 `os.OpenRoot` 打开的目录 |
| `environment` | `Environ` 为 nil 时复制宿主环境，传 `[]string{}` 提供空环境 |
| `exec` | 设置 `Exec` 启用本地执行，默认关闭，见[外部命令](#外部命令) |

两种 Host 都接受 `Limits`、`MaxSessions`、`Budget`、`Observer` 和 `Interceptors`，详见 [RPC 容量](RPC.md#容量与大文件传输)。
Go 的零值限制使用默认值，负数会使构造失败。每个实例默认允许 8 MiB 在途 FFI 字节。
请求按路由的 UTF-8 字节数和载荷长度计费，回复也占用同一额度，直到实例接收或丢弃回复。
`ffi.NewMux` 按精确路由转发具名调用。

`InstanceOptions.Entropy` 可注入熵源。熵源在实例内串行读取，其他任务可继续运行。
实现 `ReadContext(context.Context, []byte) (int, error)` 可响应取消。使用普通 `io.Reader` 时，实例关闭会等待读取返回。

Instance 只拥有自己打开的 FFI 会话。创建方先关闭各实例，再关闭共享 Host。
Host 构造函数接管传入和工厂成功返回的 Provider，构造失败或 Host 关闭时逆序调用非空的 `Provider.Close`。
工厂负责清理自身失败时的资源，外部共享客户端由创建方关闭。

### 实例时钟

嵌入时，`time.Now()` 默认返回 Unix 纪元（1970-01-01 00:00:00 UTC）加上实例创建后单调经过的时间。
等待、休眠和暂停期间继续计时，跨调用与热更新保持连续。新实例重新计时。与外部时间戳比较时需使用相同的时间基准。

- `runtime.InstanceOptions.Clock` 优先级最高。确定性测试可注入 `runtime.NewManualClock`。
- CLI 的 `run`、`test` 和调试默认使用本机时间。Go 嵌入时可在 `host.DefaultOptions.Capabilities` 中加入 `"clock"`，或通过 `clock.NewClockProvider` 安装自定义来源。
- 远端可用 `clock.NewClockProvider(clock.System{})` 提供本机时间。客户端设置 `Fallback` 并在 `FallbackContracts` 中列出 `clock.ClockContract()`。本地服务优先。缺少来源或绑定返回 `unimplemented` 时使用相对时间。

未注入时钟且初始镜像含取时指令时，宿主在模块初始化前通过[时钟契约](stdlib/host/clock/clock.mrpc)采样一次并释放绑定。
从收到样本起，实例按本地单调时间推进。断线后继续计时，网络延迟和时钟漂移不会自动校正。
授权失败、采样错误、非法纳秒、取消或超时会终止实例创建。授时最多等待 10 秒，调用方和 Go 的 `MaxScopeDuration` 可缩短期限。
普通时间运算和定时器无需连接。宿主执行和 RPC 期限独立计时。

### 外部命令

`os/exec`、`os.StartProcess` 和 `os.Pipe` 共用进程服务。Unix 上的 `run`、`test` 和 DAP 默认可启动任意本地程序，继承 CLI 的环境和工作目录，`-C` 同步设置 `PWD`。
**子进程拥有执行端的系统权限**，可以访问 VM 文件系统根目录以外的资源。

将以下程序保存为 `copy.mgo`，执行 `mini-go run copy.mgo`。

```go
package main

import (
	"os"
	"os/exec"
	"strings"
)

func main() {
	cmd := exec.Command("cat")
	cmd.Stdin = strings.NewReader("hello\n")
	cmd.Stdout = os.Stdout
	if err := cmd.Run(); err != nil {
		panic(err)
	}
}
```

即使指定 `-rpc`，CLI 也优先绑定本地进程服务。Go 嵌入可用 `host.New` 注入自定义 Provider。
[本地配置](stdlib/host/exec/provider.go)中，`Exec.Directory` 默认沿用 `DefaultOptions.Directory`，`Exec.Environ` 独立配置。

- `Programs` 为 nil 时允许任意程序和工作目录。传入绝对路径列表可限定程序，并将工作目录限制在 `Directory` 及其子目录。空列表仅开放管道。
- 裸命令名按 `Exec.Environ` 中的 `PATH` 查找。省略 `PATH` 时按 `Programs` 顺序查找，`PATH=` 表示搜索目录为空。
- `Exec.Environ` 默认为空。`Cmd.Env` 为 nil 时直接在执行端继承，指定 `Cmd.Dir` 会更新 `PWD`。`os.StartProcess` 在 `Env` 为 nil 时原样继承 `PWD`。
- 显式设置 `Env` 会替换整个环境，空切片可清空环境。传递环境变量受 [RPC 消息大小](RPC.md#容量与大文件传输)限制。无法取得继承环境时，`Cmd.Environ()` 返回 nil。
- `Authorize` 可审核最终命令、参数和环境。远端绑定可用 [`router.Options.Authorizer`](rpc/router/router.go) 限制。

每个 provider 默认允许 16 个待启动或运行中的作业、128 个管道端点，每个进程最多 16 个额外文件。
准备期限 10 秒，运行上限 5 分钟。每个管道读端默认累计最多读取 64 MiB，超过时返回 `resource_exhausted`。
长输出可调高 `Exec.MaxOutputBytes` 并用 `io.Copy` 逐块处理。`Output` 和 `CombinedOutput` 会在 VM 内收集全部数据。

普通文件和控制台通过管道复制数据。`ExtraFiles` 接受同一绑定的 `os.Pipe` 端点。
父侧应及时关闭交给子进程的端点，通过另一端通信。用 `StdoutPipe` 或 `StderrPipe` 时先读完再调用 `Wait`。

`Process.Kill` 仅终止直接子进程。`Release` 放弃句柄，宿主继续负责回收。
进程资源归绑定所有，实例关闭会清理在运行的作业。长驻实例中可用 `CommandContext` 设置单次任务期限。
Linux 6.9 及以上支持用 pidfd 在组长退出后继续管理同组后代。完整进程树隔离需要执行环境提供系统级限制。

## 热更新

初版与候选 Program 都使用 `Config.CodeMode: compiler.CodeReloadable`，或通过 CLI 的
`-code-mode reloadable` 构建。先编译完整的新 Program，再准备并提交补丁。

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
正在执行的调用、派生任务、defer 和已有闭包沿用原版本。补丁提交后启动的入口使用新版本。
标识和类型均相同的全局变量保留原值，新增或类型变化的变量使用新存储。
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
`.` 选择根包，`./...` 选择包树。显式传入的 `.mgo` 文件须在同一目录，只有列出的文件组成入口包。`fmt` 也接受 `.mrpc`。

`build`、`run`、`check`、`test`、`doc` 和 `asm generate` 可重复指定 `-source import/path=directory`。
`run -timeout` 限制 main 的运行时间，默认不限时。`-shutdown-timeout` 限制关闭等待时间，默认 30 秒。
`-max-steps=0` 使用默认步数预算，`-max-steps=-1` 解除累计步数限制。其他选项见 `mini-go run -h`。

`test` 接受目录包模式。`-run` 和 `-skip` 用正则表达式选择与排除测试，`-count N` 用独立实例
重复执行 N 次。`-changed-file` 可重复指定相对工作目录的路径，从所选包中筛出受影响的包。
子目录中的资源按 `//go:embed` 指令归属，删除文件也可传入原路径。生产代码的变更会传递到依赖它的包，测试代码的变更只影响本包。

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

[字节查找示例](examples/asm/index_byte.mgo)用 [`asm.Has`](docs/reference/packages/vm/asm.md) 查询 [`ops.find_byte`](docs/reference/packages/vm/asm/ops.md)。可用时执行 `return asm ops.find_byte s, key`，否则用源码逐字节查找。

`asm.Has(ops.find_byte, ops.sha256_compress)` 要求两条指令都可用。直接执行不可用的指令会在调用点报错。

### 依赖库指令

标准库和第三方库都在定义包中用 `asm op` 声明签名。

```go
package ops

import "vm/asm"

asm op sum_u32(src []uint32) uint64

func Sum(xs []uint32) uint64 {
	if asm.Has(sum_u32) {
		return asm sum_u32 xs
	}
	var total uint64
	for _, x := range xs {
		total += uint64(x)
	}
	return total
}
```

导入为 `vec` 后可写 `asm.Has(vec.sum_u32)` 和 `n := asm vec.sum_u32 xs`。指令可以独立成句，也可占据整个赋值右侧、变量初始值或返回值列表。[调用示例](testdata/asm/source/main.mgo)包括零输入、负数和多结果。

宿主从可信源码生成绑定，按需选择输出端，构建标签与应用保持一致。

```sh
mini-go -C testdata/asm/source asm generate -module example.org/fast \
  -go-out ../generated/ops.go -go-package generated \
  -rust-out ../generated/ops.rs -ts-out ../generated/ops.ts ./ops
```

各端将生成的指令描述与同步处理器配对。标准指令和库指令的键必须唯一，镜像和绑定的签名指纹必须一致。注册方式见 [Go](#go-处理器)、[Rust](playground/runtime-rust/USAGE.md#扩展指令) 和 [TypeScript](playground/runtime-typescript/README.md#扩展指令)。

### Go 处理器

将 `SumU32Spec` 和处理器组成 [`runtime.InstructionBinding`](runtime/instructions.go)，用 [`extension.Set`](#标准库与第三方扩展) 或 `runtime.NewInstructionSet` 组装后传给 `runtime.InstanceOptions.Instructions`。见[完整示例](integrations/instructions_test.go)。

用 `bytecode.ParseExtensions` 解析 `vm/asm/ops#find_byte@1` 这样的完整键。`LoadOptions.DisabledExtensions` 和 `InstanceOptions.DisabledExtensions` 任一项都可禁用指令。热更新沿用实例策略，重新应用新程序的加载策略。

- `f.Input(i)` 提供槽字节 `Raw` 和数据区 `Data`。遍历 `Len` 个元素，按本端布局用 `i*Stride + Elem.Field("N").Offset` 定位字段。
- 标量用 `Bits` 和 `SetBits` 读写，也可向 `Result(i)` 写入完整结果槽。每个结果都要赋值，以最后一次写入为准。
- 处理器具有 unsafe 语义，可能并发执行。借用仅在同步回调内有效。字符串和按值传入的数组、结构体只读。通过切片或指针原地修改时，注意重叠区间和引用有效性。

每条指令计一步。回调异常会使实例故障，原地写入可能已生效。取消、GC 和热更新可能要等回调返回，长任务可由库主动分段。

## 导出执行镜像

在开发机或 CI 上使用匹配 SDK 版本的原生 Go CLI。要向 Rust、Node.js 或浏览器交付命令行程序，可运行
`mini-go build -o program.json main.mgo`。对带有 `main` 的根包，省略 `-entry` 时生成名为
`default` 的入口。库函数可用可重复的 `-entry 名称=函数` 显式导出。
入口按包级函数名解析，同名类型方法通过实例的方法调用使用。

在本仓库根目录运行以下示例，会把调试文件写到指定目录，入口 `default` 返回 42。

```sh
mini-go -C testdata/debug/source build -O 2 -module sample -entry default=Answer \
  -o /tmp/mini-go-demo/image.json -symbols-out /tmp/mini-go-demo/symbols.json \
  -sources-out /tmp/mini-go-demo/sources.json .
```

`-o` 是执行镜像输出文件，`-symbols-out` 可选，包含与镜像 hash 匹配的断点与栈映射。
`-sources-out` 可选，包含本次构建所选文件的源码全文，以 `mini-go://模块路径/文件路径` 为键。
文件路径相对 `-C` 解析。可按[断点示例](testdata/debug/breakpoint.json)查看内联栈。
`build` 接受与 `run` 相同的模块、额外源码映射、tag 和优化级别。源码检查通过后才写入指定文件。
`-code-mode` 默认为 `fixed`，需要[热更新](#热更新)时选 `reloadable`。
各输出路径必须不同，已有输出须为普通文件。

Go 嵌入方调用 `(*compiler.Compiler).PrepareContext`，确认 `Checked.OK()` 后，按用途选择 [bytecode](runtime/bytecode/) 接口。

| 对象 | 编码 | 从流读取 |
| --- | --- | --- |
| 完整执行镜像 | `EncodeExecutionImage` | `ReadExecutionImage` |
| 独立调试符号 | `EncodeProgramSymbols` | `ReadProgramSymbols` |
| 单包的 Base64 JSON 字符串 | `EncodeJSON` | `ReadJSON` 或 `ReadJSONWithInputLimit` |

内存中的单包用 `DecodeJSON` 解码。查看展开的诊断对象用 `CanonicalJSON`。

Rust 的 `Program::load` 和 TypeScript 的 `createRuntime` 加载构建好的镜像。离线浏览器应用应随应用交付这些镜像。
用 [Rust 调试器](playground/runtime-rust/USAGE.md#调试预编译程序)的 `mini-go-tools dap` 加载镜像、可选符号与源码映射。

## 离线 PGO

`run -profile-out` 附加符号并采样 guest 源码位置，`build/run/test -pgo` 显式读取采样结果。
O2 优先内联热点调用，编译缓存按采样内容区分。
`build` 和 `run` 可加 `-trace-inline` 查看内联决策。嵌套调用显示源码中的直接调用方和调用表达式位置。
`-pgo` 文件为单个 JSON 对象，CLI 文件上限为 16 MiB。

```sh
mini-go run -O 2 -profile-out /tmp/guest-profile.json main.mgo
mini-go build -O 2 -pgo /tmp/guest-profile.json -o program.json main.mgo
```

Go 嵌入方可将 `Execution.GuestProfile()` 的 JSON 解码为 `compiler.Profile`，传入 `Config.Profile`、
`compiler.Options.Profile` 或 `compiler.Request.Profile`。采样时为 Program 附加本次构建的符号。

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

## 编辑器与调试

[VS Code 扩展](vscode-ext/README.md)提供源码编辑、MRPC 契约检查、测试和调试。其他编辑器可通过标准输入输出接入以下服务。

每个项目启动一个 `mini-go lsp`，在 `workspaceFolders` 中传入项目根的绝对 `file:` URI。
`initializationOptions` 接受 `module`、`sources` 和 `tags`。`sources` 中每项包含 `module` 和 `directory`，相对路径从项目根解析。

- `scriptDirectories` 指定独立脚本目录，散文件可用 `standalone: true`。
- `excludeDirectories` 排除整棵目录树。`projectDirectories` 是路径数组，如 `["cases"]`，父项目只索引该目录的直属文件。子项目由客户端分别启动服务。
- 对标准库和依赖的只读 URI，用 `workspace/textDocumentContent` 读取内容，并同步打开和关闭事件，以便在依赖内继续导航。

嵌入时，将 `Directory.Locations` 传给 `lsp.Workspace.Locations` 和 `dap.LaunchTarget.Locations`。虚拟源码通过 LSP 的模块 URI 或 DAP 的 `sourceReference` 读取。
使用[语言服务](compiler/language/update.go)时，先打开文档，再按递增版本修改，最后关闭。文档挂起后，用挂起版本或更高版本的全文恢复。

`mini-go dap` 从源码启动。`launch` 请求的 `cwd` 指定工作目录，`root` 选择包或单文件，`codeMode` 对应 `-code-mode`。
磁盘内容变更后，用 `source` 请求读取编译时快照。调试已导出的镜像见 [Rust 调试器](playground/runtime-rust/USAGE.md#调试预编译程序)。

调试器按 Go 转义规则显示字符串。Go 的调试事件与 `ProjectExecutionError` 使用 `runtime.DebugString`
保留原始字节。JSON 对有效 UTF-8 使用字符串，对其余内容使用 `{"bytes":"..."}`，其中为标准 Base64。

## Go 源码语义

移植 Go 包时，将源码保存为 `.mgo`，用[逻辑模块映射](#cli)提供依赖。宿主负责选择平台文件。
默认导入名取自包声明，例如 `import "math/rand/v2"` 后使用 `rand.Int()`。

- 源码使用 UTF-8。字符串和结构体标签按字节保存，`"\xff"` 的长度为 1，`range` 遇到每个非法字节产生一个 U+FFFD。Go 宿主用 `runtime.HostString` 和 `HostValue.StringValue()` 传递原始字节。
- `for` 和 `range` 用 `:=` 声明的循环变量逐轮绑定，`=` 沿用已有变量。支持整数和函数 `range`。迭代器应在返回前完成所有 `yield` 调用，并在 `yield` 返回 false 后停止。
- 支持泛型别名、泛型方法、`new(表达式)` 和提升字段初始化。相同泛型类型在不同包用同一组类型实参实例化时，具有相同的[类型身份](testdata/syntax/oracle/valid/generic_names.mgo)。
- [嵌入字段](testdata/syntax/oracle/valid/embedded_fields.mgo)按声明名访问。嵌入 `type P = *T` 中的 `P` 时，字段名为 `P`，方法按 `*T` 提升。浅层同名字段或方法会遮蔽深层方法。
- `[N]T(s)` 复制切片前 N 个元素，`(*[N]T)(s)` 与切片共享存储。两者在 `len(s) < N` 时都会 panic。
- [`unsafe`](docs/reference/packages/unsafe.md) 提供 `Sizeof`、`Alignof`、`Offsetof`。三端与 `reflect` 共享 64 位逻辑布局，指针占 8 字节，字符串和接口占 16 字节，切片占 24 字节。查询不执行实参，也不访问宿主地址。

更多可运行示例见 [Go 差分语料](testdata/syntax/oracle/README.md)。移植前还需核对[标准库 API](#标准库)和[宿主能力](#宿主能力)。

## 标准库

Mini-Go 的语言、Unicode 数据与标准库版本独立于宿主 Go。标准库选用 [Go 1.27.5 源码](stdlib/upstream/go1.27.5.sha256)，
针对 VM 和宿主服务提供适配。可导入的包、声明和扩展见[标准库参考](docs/reference/README.md)。

| 使用场景 | 实例内的行为 |
| --- | --- |
| 格式化与控制台 | `fmt.Sprintf` 和显式传入的 Reader、Writer 可独立使用。`fmt.Print` 和 `fmt.Scan` 使用 `console`。内建 `print`、`println` 忽略写入错误，需要处理错误时用 `fmt` |
| 文件与环境 | `os` 使用实例的文件系统和环境。缺少环境服务时，`os.LookupEnv` 返回空字符串和 `false` |
| 外部命令 | [`os/exec`](docs/reference/packages/os/exec.md) 通过[进程服务](#外部命令)运行，`syscall` 提供进程相关数据类型和信号 |
| 网络 | `net` 提供 `Addr`、`Conn` 接口与内存连接 `net.Pipe` |
| 时间与编码 | `time.Now()` 使用[实例时钟](#实例时钟)，`time.Local` 默认采用 UTC。`encoding/json` 使用 Go 的 v1 语义 |
| 反射 | `reflect.Value.Pointer` 和 `fmt` 的 `%p` 使用实例内的标识。nil 对应零，切片按起点标识。该值不能用于访问宿主内存 |

[`reflect.Value.Bytes`](docs/reference/packages/reflect.md) 返回共享存储的视图，适用于元素种类为 `Uint8` 的切片和可寻址数组。

文件路径和环境值通过 [MRPC 字节串](RPC.md#契约与生成)传递。Go 宿主可使用
[`os.Root` 限定目录](stdlib/host/os/rooted.go)或[内存文件系统](stdlib/host/os/memory.go)。
自定义 [`Filesystem`](stdlib/host/os/filesystem.go) 负责 `MkdirAll` 和 `RemoveAll` 的递归授权与工作量限制。

- 用 `io.Copy` 流式传输大文件。`ReadFile` 需要容纳整个文件。
- `ReadAt`、`Write` 和 `WriteAt` 按[传输限额](RPC.md#容量与大文件传输)自动分块，出错时返回已确认的长度。同一句柄上的写入有序，跨句柄写入可能交错。
- `File.ReadDir(n)` 在 `n > 0` 时可能返回短页，读到 EOF 才表示结束。`n <= 0` 时汇集全部剩余条目。`os.ReadDir` 按名称排序。

缺少控制台或文件系统服务时，`fmt.Print` 或 `os.Open` 返回的错误可用
`errors.Is(err, errors.ErrUnsupported)` 判断。
