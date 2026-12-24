# Rust 原生使用指南

安装、功能开关与镜像生成见 [README](README.md)。

根路径的 `mini_go::Instance` 是线程安全的共享执行句柄，适合异步宿主和多个调用方共享。
`mini_go::instance::Instance` 由单一调用方推进，适合用 `poll_steps` 接入宿主事件循环。
两者共享同一套 `Program`、FFI 和资源语义。

## 加载镜像并执行

用 `Program::load` 加载 JSON 镜像。gzip 镜像先用 `loader::DecodedImage::decode_gzip` 解码，再交给 `Program::prepare`。
多个实例可共享同一个 `Program`。读取或构造镜像中的二进制包体时，使用 `contract::binary` 的 `decode_package` 和 `encode_package`。

用 `LoadOptions.supported_extensions` 设置 Program 允许的计算助记符，用 `InstanceOptions.supported_extensions`
设置实例策略，例如 `find_byte`。底层 VM 可用 `instance::Instance::with_operation_policy` 指定实例策略。
查询取后端实现与两级策略的交集。省略策略使用本端实现，空集合选择源码回退。热补丁保留实例策略。

[依赖库指令](../../USAGE.md#依赖库指令)在允许列表中使用完整键。将生成的指令描述与同步处理器配对，
用 `InstructionSet::new` 创建指令集并赋给 `InstanceOptions.instructions`。
例如[求和处理器](src/program/operation_tests.rs)用 `f.read(0, i, &[])` 读取首个输入的第 `i` 项，求和后用 `f.set_bits(0, sum)` 返回结果。

通过 `HostValue::string("中文")` 传入 UTF-8 文本，也可用 `HostValue::string(vec![0xff, 0])`
保留任意字节。`HostValue::bytes` 构造 `[]byte`。读取字符串或字节切片结果时，
`snapshot.bytes(&snapshot.roots[0])?` 复制该值可见范围内的字节。

以下程序读取[快速开始](README.md#安装与快速开始)中的 `arithmetic.json`，传入整数 10，返回 55。
示例将步数上限设为 100 万，将驻留容量设为 256 MiB。

```rust
use mini_go::{
    HostValue, InstanceOptions, Limits, LoadOptions, Program, RuntimeError, ffi::Cancellation,
};
use std::sync::Arc;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let path = std::env::args().nth(1).ok_or("expected image path")?;
    let program = Arc::new(Program::load(
        &std::fs::read(path)?,
        LoadOptions::default(),
    )?);
    let instance = program.instantiate(InstanceOptions {
        limits: Limits {
            max_steps: 1_000_000,
            max_guest_bytes: 64 << 20,
            max_resident_bytes: 256 << 20,
            ..Default::default()
        },
        ..Default::default()
    })?;
    let cancellation = Cancellation::default();

    let outcome = (|| -> Result<_, RuntimeError> {
        let execution = instance.start("default", &[HostValue::int(10)])?;
        let snapshot = execution.wait(&cancellation)?;
        execution.wait_scope(&cancellation)?;
        Ok(snapshot)
    })();
    let closed = instance.shutdown(&cancellation);
    let snapshot = outcome?;
    closed?;
    println!("{:?}", snapshot.roots);
    Ok(())
}
```

`LoadOptions` 默认限制镜像与包体总长各为 64 MiB，最多 513 个包（含根包）。
`Limits` 控制实例的执行与存储预算，零值使用默认值。`UNLIMITED_STEPS` 只解除累计步数限制，宿主用取消令牌控制期限。

`start` 复制输入。返回的 `HostSnapshot` 独立持有结果并保留别名，实例关闭后仍可读取。

## 等待、取消与关闭

| API | 语义 |
| --- | --- |
| `Execution::wait` | 推进入口并等待入口结果；取消参数会取消 scope |
| `Execution::wait_scope` | 等待派生 task 和宿主调用收敛；取消参数只停止本次等待 |
| `Execution::cancel` | 取消整个 scope，包括后台 task 和宿主调用 |
| `Instance::shutdown` | 停止新调用并等待实例资源关闭 |

正常返回会执行 defer，取消时不保证执行。需要后台任务自然结束时先等 scope 完成。
所有实例关闭后再关闭共享的 `Executor`、Host、Endpoint 与后端。

## 手动推进与并行执行

`mini_go::instance::Instance::poll_steps(count)` 每次最多执行 `count` 个逻辑步，
通过 `Instance::wake` 取得异步事件唤醒器。等待时在轮询前读取 `Wake::epoch`，按观察到的 epoch 调用
`Wake::wait`，避免遗漏轮询期间到达的事件。长期运行示例见 [long_running.rs](examples/long_running.rs)。

共享句柄通过 `InstanceOptions::parallelism` 设置实例内同时推进的 task；多个实例可以共享由宿主创建的
`Executor`，关闭最后一个实例后再关闭执行器。

```rust
use mini_go::{Executor, InstanceOptions, ffi::Cancellation};

let executor = Executor::new(4)?;
let instance = program.instantiate(InstanceOptions {
    parallelism: 4,
    executor: Some(executor.clone()),
    ..Default::default()
})?;
instance.shutdown(&Cancellation::default())?;
executor.shutdown(&Cancellation::default())?;
```

启用 `rpc` 后，`rpc::VmExecutor` 将同步 VM 工作放入有界 blocking pool 并返回 Future。调用方应等待 Future
完成清理，不能把丢弃 Future 当作停止已启动工作的信号。

## 宿主能力与 FFI

将实现 `ffi::Bridge` 的共享宿主放入 `InstanceOptions::bridge`。Bridge 回调应快速返回，不能同步重入
同一实例；阻塞 I/O 交给宿主的有界执行器，再通过 `Completion` 交付结果。

[实例时钟](../../USAGE.md#实例时钟)默认从 Unix 纪元开始计时。共享实例和 `instance::Instance::with_options` 都优先使用 `InstanceOptions.clock` 注入的时钟。
启用 `stdlib-host` 后，可选择以下授时来源。

- 本地优先。将 `stdlib_host::clock::provider(Arc::new(environment::SystemClock::default()))?` 加入 `HostBuilder.providers`。
- 远端需设置 `builder.rpc.fallback` 和 `builder.fallback_contracts = Some(vec![stdlib_host::clock_binding::ClockClient::contract()])`。列表限定所有回退方法，空列表禁用回退。

授时与模块初始化在同步构造期间完成。Tokio 应用应通过 `rpc::VmExecutor::run` 执行构造和关闭。

`InstanceOptions::entropy` 由实例的有界工作队列串行读取。实现 `Entropy::read_cancelable` 可中断阻塞读取；关闭实例会等待该工作线程退出。短读伴随错误时，调用方仍收到已读取的前缀。

`HostBuilder::memory` 装配控制台、环境与内存文件系统。`MemoryHostOptions.files` 用字节路径映射到文件内容，
`environment` 接受 `key=value` 字节串快照。内存文件系统默认上限为 64 MiB 和 4096 个节点，已删除但仍打开的文件继续占用额度。

`HostOptions.budget` 在会话间共享。通过 `HostBuilder.rpc.fallback` 接入 [MRPC](../../RPC.md#rust) 时，
`os/exec` 可使用远端开放的[进程服务](../../USAGE.md#外部命令)，命令在服务端运行。

## 热更新

初版与候选镜像均由 Go 编译器以 `-code-mode reloadable` 构建。
先加载完整候选 `Program`，再准备和提交补丁：

```rust
use mini_go::{Instance, LoadOptions, PatchResult, Program, RuntimeError};
use std::sync::Arc;

fn replace_program(instance: &Instance, image: &[u8]) -> Result<PatchResult, RuntimeError> {
    let next = Arc::new(Program::load(image, LoadOptions::default())?);
    let plan = instance.prepare_patch(next)?;
    instance.apply_patch(plan)
}
```

已有命名结构的字段变更会在准备阶段返回 `type_shape_changed`，原程序继续运行。遇到 `busy` 或计划过期时重新准备。
[热更新](../../USAGE.md#热更新)保留正在执行的版本。用 `retained_revisions` 查看保留的版本，`collect_garbage` 回收无引用版本。

## 调试预编译程序

需要源码调试时，将与镜像匹配的 `ProgramSymbols` 传给 `Program::with_symbols`，再通过
`instance.debugger()` 设置断点、读取栈和恢复执行。恢复后，旧的 frame 和变量引用失效。

启用 `dap` 可将镜像字节、可选的符号 JSON 和源码映射传给 `DebugSession::launch`，或用 `bind` 连接已有实例。
启用 `dap-stdio` 后，`DebugSession::serve` 接受调用方的 Tokio 输入和输出流。仓库命令 `mini-go-tools dap`
提供 stdio 入口。DAP 的 `launch.arguments` 接收 `image` 和可选的 `symbols` 文件路径，`entry` 默认取
`default`，`sources` 接收解析后的源码映射对象。断点的 `source.path` 使用该映射中的 URI。

用同一快照的原生 Go 工具在开发机或 CI 构建业务程序。编译命令和输入产物见[导出执行镜像](../../USAGE.md#导出执行镜像)。
