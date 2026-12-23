---
name: minigo-language
description: 排查 Mini-Go 源码与 Go 的语义差异、优化或缓存失效，以及项目加载、LSP 和 VS Code 的源码导航问题。
---

# 定位首次偏差

## 源码行为

用[语言差分](../../../testdata/syntax/oracle/README.md)对照原始输入。先区分工具链构建失败、源码诊断和程序输出，再比较各优化级。

- 不同环境结果不一致时，先核对入口、标签、导入图和依赖摘要。用同一快照对比冷、热构建，检查查询、加锁和保存所用的缓存身份。
- 泛型检查定义包绑定、遮蔽与约束。优化检查求值顺序、别名、defer/recover 和内联位置。镜像一致但执行或调试有差异时查 [VM](../minigo-vm/SKILL.md)。

## 编辑器行为

- 对照 [CLI](../../../USAGE.md#cli) 和[扩展](../../../vscode-ext/README.md#工作区设置)选中的项目根、包或单文件、源码映射与标签。嵌套项目、符号链接和只读依赖要核实文档归属。
- 在 [language](../../../compiler/language/) 比较未保存、外部写入和关闭后的快照。失效范围包括测试、父包嵌入资源和未打开的引用方。
- 快照正确时，在 [LSP](../../../tooling/lsp/) 核对文档版本、UTF-16 位置与请求顺序。契约编辑见 [MRPC](../minigo-rpc/SKILL.md)。
