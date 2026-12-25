---
name: minigo-vm
description: 定位 Mini-Go 镜像加载、asm 执行、三端 VM 调度与计费、实例生命周期、Worker、热更新和 DAP 调试问题。
---

# 跟踪状态与所有权

从[状态归属](../../../ARCHITECTURE.md#执行状态与生命周期)确定提交点和可见结果。跨端比较使用[同一输入](../../../testdata/README.md#执行与字节码)。

- 加载问题从 [Go 模型](../../../runtime/bytecode/)追到编解码与各端加载器。核对操作数、效果、版本域和摘要，检查失败后原状态。
- [指令执行](../../../testdata/asm/)对照绑定和两级策略，检查热更新前后 `asm.Has` 与实际调用。区分[契约生成](../minigo-language/SKILL.md)与本端槽位、步长和偏移。
- 执行偏差比较单步、连续执行与调试的结果、逻辑步数和异常位置。控制权交接时核对已执行步数和恢复点，取消与唤醒交错时核对等待记录与已交付的值。
- 存储变动对照[逻辑费用](../../../runtime/bytecode/storage_cost.go)与[测试向量](../../../testdata/runtime/storage_cost.json)。跟踪预留、提交、回滚和 GC 根。值跨表示转换时核对[原始字节](../../../testdata/syntax/oracle/vm/stdlib_byte_views/main.mgo)、类型身份和别名。
- 区分入口返回、scope 结束与实例关闭。热更新后跟踪旧执行、闭包与全局存储，回收后核对仍被引用的版本。
- 调试时区分 [Go 源码启动](../../../tooling/dap/) 和 [Rust 镜像启动](../../../playground/runtime-rust/USAGE.md#调试预编译程序)。核对符号、编译时源码和内联位置，检查恢复后旧引用的失效。
