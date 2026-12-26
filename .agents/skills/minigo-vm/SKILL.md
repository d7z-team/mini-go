---
name: minigo-vm
description: 定位 Mini-Go 镜像加载、asm 执行、三端 VM 调度与计费、实例生命周期、Worker、热更新和 DAP 调试问题。
---

# 跟踪状态与所有权

从[状态归属](../../../ARCHITECTURE.md#执行状态与生命周期)确定提交点和可见结果。跨端比较使用[同一输入](../../../testdata/README.md#执行与字节码)。

- 加载从[包编码](../../../runtime/bytecode/json.go)追到[镜像](../../../runtime/bytecode/program.go)和[独立符号](../../../runtime/bytecode/symbols.go)。分别核对原始字节、摘要、版本域与结构限额。
- [扩展指令](../../../testdata/asm/)核对绑定、加载和实例策略，再查本端槽位、步长与偏移。契约生成见[编译器](../minigo-language/SKILL.md)。
- 执行偏差对照单步与连续执行的结果、步数和恢复点。取消与唤醒交错时检查等待记录、已交付值和 scope 的终态。
- 存储变动按[逻辑费用](../../../runtime/bytecode/storage_cost.go)追踪预留、提交、回滚与 GC 根。跨表示转换核对字节、类型身份和别名。热更新后检查旧执行和闭包持有的版本。
- DAP 区分 [Go 源码启动](../../../tooling/dap/)与 [Rust 镜像启动](../../../playground/runtime-rust/USAGE.md#调试预编译程序)。对照编译时源码、内联位置和恢复后的引用有效期。
