---
name: minigo-language
description: 排查 Mini-Go 编译、类型与方法集、asm 声明、缓存、工作区快照和 LSP 语义问题。
---

# 定位首次偏差

## 源码与编译

- 共有语义用 [Go 差分](../../../testdata/syntax/oracle/README.md)对照诊断、求值顺序和输出。按优化级别定位首次偏差。
- 类型问题交叉检查[选择器](../../../compiler/semantic/selection.go)、[接口实现](../../../compiler/types/relations.go)和[公开 API](../../../compiler/analysis/analysis.go)，注意嵌入层级、别名与泛型实参。
- [库指令](../../../testdata/asm/source/)对比直接调用与仅查询可用性时保留的契约。镜像一致但执行不同，查 [VM](../minigo-vm/SKILL.md)。

## 编辑器

- 固定[项目配置](../../../vscode-ext/README.md#工作区设置)，用相同内容的全新构建对照[连续编辑](../../../compiler/workspace/overlay.go)和缓存命中结果，包含父包嵌入资源和未打开的引用方。
- 在 [language](../../../compiler/language/update.go) 区分文档接收与分析发布，在 [LSP](../../../tooling/lsp/) 核对源码归属、版本、UTF-16 位置和请求顺序。契约编辑见 [MRPC](../minigo-rpc/SKILL.md)。
