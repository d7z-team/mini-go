---
name: minigo-vm
description: 修改 Mini-Go 字节码、镜像加载、跨端 VM、调度、GC、资源计费、Worker、热更新或 DAP 调试状态时使用。
---

# 跟踪状态与契约

从[状态归属](../../../ARCHITECTURE.md#执行状态与生命周期)确定操作前后的所有者、提交点及可见结果。优先以最小字节码程序和精确 `PollSteps` 复现，跨端行为用[共享输入](../../../testdata/README.md#执行与字节码)。

- 镜像从 [Go 模型](../../../runtime/bytecode/)追到编解码、规范与各端加载器。核对编号、操作数、效果、版本域和摘要。验证截断、尾随数据、非法字段与失败后的原状态。
- 存储变动对照[逻辑费用](../../../runtime/bytecode/storage_cost.go)与[执行向量](../../../testdata/runtime/storage_cost.json)。检查预留、提交、释放、GC 根、别名和帧复用。对比正常执行、精确轮询与调试的费用和异常 PC。
- 调度和关闭区分入口返回、scope 结束与实例关闭。用少量可重放的交错验证等待取消、迟到事件和最终资源归还。热更新检查安全点、基准 revision、旧执行、闭包与全局存储。
- 调试区分 [Go 源码启动](../../../tooling/dap/) 和 [Rust 镜像启动](../../../playground/runtime-rust/USAGE.md#调试预编译程序)。按镜像匹配独立符号，按摘要核对编译时源码与[编辑器文档](../minigo-language/SKILL.md#编辑器行为)。检查内联位置、继续执行后旧帧和变量引用的失效、断开后的资源清理。

Rust 区分共享 `Instance` 与 `instance::Instance`，核对 feature 和异步取消。TypeScript 的 VM 和 Worker 生命周期归共用 runtime，检查输入所有权、BigInt 和图快照语义。
