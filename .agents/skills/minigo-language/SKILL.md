---
name: minigo-language
description: 处理 Mini-Go 与 Go 的语法和类型差异、编译优化、缓存失效，或排查项目加载、LSP 和 VS Code 导航时使用。
---

# 定位首次偏差

## 源码行为

用原始 `.mgo` 按[差分语料](../../../testdata/syntax/oracle/README.md)复现。比较 Go 和各优化级的诊断或输出，分开构建日志与程序输出。

- 先核对入口、构建标签与导入图。泛型核对定义包绑定、遮蔽与约束。优化核对求值顺序、别名、异常 PC、defer/recover 和内联链。
- 缓存使用相同快照查询、加锁和保存。比较冷、热构建及依赖摘要变化。影响镜像时核对[跨端执行预期](../../../testdata/runtime/execution_expected.json)和[调试符号](../minigo-vm/SKILL.md)。

## 编辑器行为

1. 用 [CLI](../../../USAGE.md#cli) 对照编辑器实际选择的项目根、包或单文件、`-C`、`-module`、`-source` 和标签。嵌套项目和符号链接要核对路径基准与文档归属。
2. 在 [language](../../../compiler/language/) 比较打开、未保存、外部写入和关闭后的快照。检查测试文件和父包 `//go:embed` 的失效范围。引用与重命名要覆盖未打开的使用方。
3. 在 [LSP](../../../tooling/lsp/) 核对文档版本、UTF-16 位置与请求顺序。[VS Code](../../../vscode-ext/) 用连续跳转验证只读依赖仍归原项目。契约编辑见 [MRPC](../minigo-rpc/SKILL.md)。
