# Rust 原生使用指南

安装、功能开关与镜像生成见 [README](README.md)。

创建前用 `InstanceOptions` 配置时钟、熵源和 Bridge，再按宿主的调度方式选择实例。

| 实例 | 创建与初始化 |
| --- | --- |
| 多个调用方共享的 `mini_go::Instance` | `program.instantiate(options)` 同步完成授时和模块初始化 |
| 由宿主事件循环推进的 `mini_go::instance::Instance` | `instance::Instance::with_options(program, &options)` 完成授时，再调用 `initialize_root(&options.cancellation)` 初始化模块 |

## 加载镜像并执行

[可运行示例](examples/precompiled.rs)用 `Program::load` 加载 JSON 镜像，复用同一实例调用整数入口。多个实例可共享 `Arc<Program>`。gzip 镜像先用 `loader::DecodedImage::decode_gzip` 解码，再交给 `Program::prepare`。

`start` 复制输入。用 `HostValue::string("中文")` 传入 UTF-8 文本，`HostValue::string(vec![0xff, 0])` 保留任意字节，字节切片可直接用 `instance.start("default", &[HostValue::bytes(input)])?` 传入。转换预算包含值本身和字节内容。
返回的 `HostSnapshot` 保留对象别名，实例关闭后仍可读取。`snapshot.bytes(&snapshot.roots[0])?` 复制字符串或字节切片的可见范围。

`LoadOptions` 默认限制镜像与包体总长各为 64 MiB，最多 513 个包（含根包）。
通过 `InstanceOptions.limits` 覆盖 `Limits::default()` 中的个别字段。`max_steps` 由同一 scope 的任务共享，零值使用默认的 1 亿步，`UNLIMITED_STEPS` 解除步数限制。
`instance.stats().memory` 中的 `live_bytes` 是当前占用量，`total_allocated_bytes` 是累计分配量。

## 扩展指令

将[生成的指令描述](../../USAGE.md#依赖库指令)与同步处理器组成 `InstructionBinding`，用 `InstructionSet::new` 创建指令集并赋给 `InstanceOptions.instructions`。
[求和示例](tests/instructions.rs)按 `f.input(0).stride` 读取 `f.data(0)`，用 `f.set_bits(0, sum)` 返回结果。可写区域用 `data_mut` 借用，重叠复制用 `copy_bytes`。借用仅在回调内有效。

用 `LoadOptions.supported_extensions` 和 `InstanceOptions.supported_extensions` 按完整键筛选指令，例如 `vm/asm/ops#find_byte@1`。
可用范围取本端绑定与两级策略的交集。省略某级策略时该级不设限，空集合禁用全部可选指令。热更新保留实例策略。

## 等待、取消与关闭

| API | 语义 |
| --- | --- |
| `Execution::wait` | 推进入口并等待结果，执行权被占用时自动等待。取消会取消整个 scope |
| `Execution::wait_scope` | 等待派生任务和宿主调用结束。取消只停止本次等待 |
| `Execution::cancel` | 取消整个 scope，包括后台 task 和宿主调用 |
| `Instance::shutdown` | 停止新调用并等待实例资源关闭 |

正常返回会执行 defer，取消时不保证执行。需要后台任务自然结束时先等 scope 完成。
所有实例关闭后再关闭共享的 `Executor`、Host、Endpoint 与后端。

## 手动推进与并行执行

直接驱动 `mini_go::instance::Instance` 时，`poll_steps(count)` 最多推进 `count` 个逻辑步。用 `wake()` 取得唤醒器，轮询前读取 `epoch()`，返回 `Pending` 时把该值传给 `wait`，避免遗漏轮询期间的通知。

共享实例的 `Execution::poll_steps` 返回状态和实际执行步数。GC 或调试请求可能让它提前返回，按实际步数扣减预算。`busy` 表示本次未推进，可稍后重试。
`InstanceOptions.parallelism` 设置实例内可并行的任务数。多个实例可以共享宿主创建的 `Executor`。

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

启用 `rpc` 后，Tokio 应用可通过 `rpc::VmExecutor::run` 在有界线程池中创建和关闭实例。应等待返回的 Future 完成清理，丢弃它不会停止已启动的工作。

## 宿主能力与 FFI

将实现 `ffi::Bridge` 的共享宿主放入 `InstanceOptions.bridge`。回调应快速返回，避免同步重入同一实例。
阻塞 I/O 交给宿主的有界执行器，再通过 `Completion` 交付结果。

`InstanceOptions.entropy` 由实例串行读取。实现 `Entropy::read_cancelable` 可中断阻塞读取。关闭实例会等待该工作线程退出。短读伴随错误时，调用方仍收到已读取的前缀。

### 标准库宿主

启用 `stdlib-host` 后，用 `HostBuilder::memory` 装配控制台、环境与内存文件系统。`MemoryHostOptions.files` 用字节路径映射到文件内容，
`environment` 接受 `key=value` 字节串快照。内存文件系统默认上限为 64 MiB 和 4096 个节点，已删除但仍打开的文件继续占用额度。

`HostOptions.budget` 在会话间共享。配置 `HostBuilder.rpc.fallback` 接入 [MRPC](../../RPC.md#rust) 后，默认可绑定远端业务服务和[进程服务](../../USAGE.md#外部命令)，远端命令在服务端运行。
`fallback_contracts` 为 `Some` 时，仅允许与列表中契约精确匹配的方法，空列表禁用回退。

[实例时钟](../../USAGE.md#实例时钟)默认从 Unix 纪元开始计时，优先使用 `InstanceOptions.clock`。也可通过宿主授时。

- 本地优先。将 `stdlib_host::clock::provider(Arc::new(environment::SystemClock::default()))?` 加入 `HostBuilder.providers`。
- 远端授时须在 `builder.fallback_contracts` 中显式列出 `stdlib_host::clock_binding::ClockClient::contract()`。

## 热更新

初版与候选镜像均由 Go 编译器以 `-code-mode reloadable` 构建。
先加载完整候选 `Program`，再准备和提交补丁。

```rust
use mini_go::{Instance, LoadOptions, PatchResult, Program, RuntimeError};
use std::sync::Arc;

fn replace_program(instance: &Instance, image: &[u8]) -> Result<PatchResult, RuntimeError> {
    let next = Arc::new(Program::load(image, LoadOptions::default())?);
    let plan = instance.prepare_patch(next)?;
    instance.apply_patch(plan)
}
```

命名结构的字段变更会在准备阶段返回 `type_shape_changed`。提交时若基准版本已变化，需重新准备。
[热更新](../../USAGE.md#热更新)保留正在执行的版本。`collect_garbage()` 回收无引用版本，`instance.stats().retained_revisions` 显示保留数量。

在仓库根目录运行[长驻实例示例](examples/long_running.rs)，交替加载具有相同模块路径和入口签名的两个版本。

```bash
rt=playground/runtime-rust
out=$(mktemp -d)
for block in arithmetic closure; do
  mini-go -C "$rt/examples/blocks/$block" build -code-mode reloadable \
    -module demo -entry default=Main -o "$out/$block.json" .
done
cargo run --locked --manifest-path "$rt/Cargo.toml" --example long_running -- \
  "$out/arithmetic.json" "$out/closure.json"
```

## 调试预编译程序

需要源码调试时，将与镜像匹配的 `ProgramSymbols` 传给 `Program::with_symbols`，再通过
`instance.debugger()` 设置断点、读取栈和恢复执行。恢复后，旧的 frame 和变量引用失效。

启用 `dap` 可将镜像字节、可选的符号 JSON 和源码映射传给 `DebugSession::launch`，或用 `bind` 连接已有实例。
启用 `dap-stdio` 后，`DebugSession::serve` 接受调用方的 Tokio 输入和输出流。仓库命令 `mini-go-tools dap`
提供 stdio 入口。DAP 的 `launch.arguments` 接收 `image` 和可选的 `symbols` 文件路径，`entry` 默认取
`default`，`sources` 接收解析后的源码映射对象。断点的 `source.path` 使用该映射中的 URI。
