---
name: minigo-language
description: 定位 Mini-Go 源码解析、类型检查、asm 声明与生成、编译优化、缓存、项目加载和编辑器语义问题。
---

# 定位首次偏差

## 源码与编译

- Go 共有语义用[语言差分](../../../testdata/syntax/oracle/README.md)对照诊断和输出。按优化级别比较求值顺序、别名、defer/recover 和内联位置。复合更新与多赋值核对[左值求值](../../../compiler/lower/lvalue_planning.go)和保存的索引类型。
- 构建结果不稳定时，固定入口、标签、导入图和依赖摘要，对比同一输入的冷、热构建及缓存身份。
- 跨包泛型检查定义包绑定、遮蔽、约束与特化后的签名。
- [库指令](../../../testdata/asm/source/)比较直调和仅用 `asm.Has` 查询时保留的契约。镜像一致但执行有差异时查 [VM](../minigo-vm/SKILL.md)。

## 编辑器

- 对照 [CLI](../../../USAGE.md#cli) 和[扩展](../../../vscode-ext/README.md#工作区设置)选中的项目根、包或单文件、源码映射与标签。
- 在 [language](../../../compiler/language/) 比较未保存、外部写入和关闭后的快照。检查测试、父包嵌入资源和未打开的引用方是否失效。
- 在 [LSP](../../../tooling/lsp/) 核对文档归属、版本、UTF-16 位置与请求顺序。契约编辑见 [MRPC](../minigo-rpc/SKILL.md)。
