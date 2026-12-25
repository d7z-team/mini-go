---
name: minigo-verify
description: 选择 Mini-Go 验证范围，定位 CI、生成漂移、race、fuzz、工具链和发布问题。
---

# 重放首个失败阶段

按[工作流](../../../.github/workflows/)和[环境准备](../../../.github/scripts/setup.sh)还原输入，在原约束下重放最小目标。修复后复验原命令与[受影响的消费端](../../../DEVELOPMENT.md#日常工作流)。

- 生成漂移先核对编译器标识和清单摘要。区分本地镜像缺失和生成输入变更，按[生成规则](../../../DEVELOPMENT.md#生成与派生物)重建并复验。
- 时序失败保留种子与并发条件，用事件或屏障复现。严格期限测试避开并行构建。
- fuzz 用 `go test <包> -run '^Fuzz名称$/^种子$'` 重放，再限时变异单个目标。复验 CI 分片时沿用原提交和 `FUZZ_SHARD`，用 `make fuzz-list` 核对范围。
- 工具链不一致时对照 [Makefile](../../../Makefile)、[模块最低版本](../../../go.mod)、lint 构建版本及环境覆盖。[语言差分](../../../scripts/language-oracle.sh)与[标准库同步](../../../DEVELOPMENT.md#生成与派生物)各自选版。
- CI 或发布范围异常时核对[比较基线](../../../.github/scripts/changes.mjs)、[文件分类](../../../scripts/documentation.mjs)和[发布计划](../../../.github/scripts/release-plan.mjs)。[本地验包](../../../DEVELOPMENT.md#ci-与发布)时检查安装后的入口和文档链接。
