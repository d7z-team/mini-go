---
name: minigo-vm
description: 修改 Mini-Go 字节码、镜像加载、跨端 VM、调度、GC、资源计费、Worker、热更新或调试状态时使用。
---

# 追踪 VM 状态和契约

从[状态归属](../../../ARCHITECTURE.md#执行状态与生命周期)确定操作前后的所有者、提交点及可见结果。优先以最小 bytecode Program 和精确 `PollSteps` 重现。涉及编译语义时加入[共享语料](../../../testdata/README.md#执行与字节码)。

## 按改动核对

- 指令和镜像从 [Go 模型](../../../runtime/bytecode/)追到编解码、规范与 Go、Rust、TypeScript 加载端。核对编号、操作数、效果、版本域和程序摘要。测试截断、尾随数据、非法字段、能力守卫与失败后原状态。区分原始字节、文本表示和 JSON。
- 存储变动对照[逻辑费用](../../../runtime/bytecode/storage_cost.go)与[执行向量](../../../testdata/runtime/storage_cost.json)。检查预留、提交、释放、GC 根、别名和帧复用。对比正常执行、精确轮询与调试的费用、异常 PC 和合法执行前缀。
- 调度和关闭覆盖入口返回、scope 结束、等待取消与真实回收。交错轮询、回收、取消或迟到事件时使用可重放的少量种子，验证成功不变量和失败后的账本。
- 热更新按准备、校验基准 revision、安全点提交逐项核对。检查旧执行、闭包、全局存储和未交付结果。调试符号绑定匹配镜像，恢复执行后旧 frame 引用失效。

Rust 区分共享 `Instance` 与 `instance::Instance`，同步推进使用有界执行器，异步路径传递取消并等待清理。沿用所属 Result 和错误类型，检查目标平台和 feature。
TypeScript 共用 runtime 负责 VM、Endpoint 和 Worker 生命周期，平台入口只做适配。保留调用方二进制输入、BigInt 和图快照语义。

在仓库根按[验证矩阵](../../../DEVELOPMENT.md#日常工作流)执行，先生成再启动消费端。Rust 使用 test-release，SDK 重建公开 ESM 入口和 Worker，验证 Node 与浏览器。
