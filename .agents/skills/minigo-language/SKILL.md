---
name: minigo-language
description: 处理 Mini-Go 与 Go 的语法和类型差异、编译优化与缓存失效，或排查语言服务、LSP 和编辑器语义时使用。
---

# 定位首次偏差

## 源码行为

用原始 `.mgo` 按[差分语料](../../../testdata/syntax/oracle/README.md)复现。用 `make test-language-oracle ORACLE=valid/control_headers.mgo` 选例，比较 Go 与各优化级的输出或诊断。先排除构建日志、导入和平台选择差异。

- 沿 [compiler](../../../compiler/) 追踪文件选择、解析、类型判定、特化、HIR 和优化。泛型核对定义包绑定、遮蔽与约束。解析挂起用确定性限额定位。
- 优化核对求值顺序、别名、异常 PC、defer/recover 和内联链。缓存用同一冻结输入查询、加锁和保存，对比冷、热构建及依赖摘要变化。请求凭据与宿主实例留在当前请求。
- 修复后复验最小输入和完整差分。影响镜像时核对[跨端执行预期](../../../testdata/runtime/execution_expected.json)和[调试符号](../minigo-vm/SKILL.md)。

## 编辑器行为

先用相同源码、标签和依赖区分编译诊断与编辑器结果。检查 [language](../../../compiler/language/) 的快照、失效范围和查询，再检查 [LSP](../../../tooling/lsp/) 的文档版本、UTF-16 位置与请求顺序。用打开、连续修改、外部写入和关闭验证缓冲区归属。

[VS Code](../../../vscode-ext/) 问题对照工作区配置和 CLI 参数。区分 TextMate 着色与语义标记，契约走 [MRPC](../minigo-rpc/SKILL.md)。
