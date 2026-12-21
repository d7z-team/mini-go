---
name: minigo-language
description: 校对 Mini-Go 与官方 Go 的源码差异，修复语法、类型、泛型、编译优化、增量分析或编译缓存失效时使用。
---

# 从原始源码复现

1. 在仓库根用最小 `.mgo` 触发差异。按[语料说明](../../../testdata/syntax/oracle/README.md)选择单文件 valid、诊断 invalid、跨包 projects 或多后端 vm。保持源码原样，输出确定，保留上游版权与工具链来源。
2. 用 `make test-language-oracle ORACLE=valid/control_headers.mgo` 的形式筛选。对照官方输出与三档优化，诊断同时检查位置和 [Mini-Go 错误标记](../../../compiler/syntax_oracle_test.go)。先排除构建日志、宿主导入和平台选择差异。
3. 沿 [compiler](../../../compiler/) 查找首次偏离的阶段。模块和文件选择归 workspace，语义归 semantic 与结构化 types，特化后再检查具体类型。区分解析、类型判定、生成 HIR、优化和 VM 执行。语法终止性使用确定性限额，避免用超时或 recover 掩盖挂起和 panic。
4. 修改源码后按照[生成与派生物](../../../DEVELOPMENT.md#生成与派生物)更新，先复验最小输入，再跑完整差分。vm 场景同步[执行预期](../../../testdata/runtime/execution_expected.json)，核对各后端独立运行的结果。

## 按影响追踪

- 泛型和增量构建检查定义包绑定、词法遮蔽、约束、导出摘要与跨文件失效。缓存的查询、锁定和保存使用同一份冻结输入。请求 context、凭据和宿主实例只用于当前请求。
- 优化核对求值次数和顺序、别名、异常 PC、defer/recover 与真实帧。使用独立缓存观察 `-trace-inline`，对照冷、热构建及候选体新增、变化和缺失时的失效。
- 核对独立符号、内联链、LSP 诊断和 DAP 位置。改动镜像时同时检查 [VM 加载](../minigo-vm/SKILL.md) 和跨端调试输入。
