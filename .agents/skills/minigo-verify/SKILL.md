---
name: minigo-verify
description: 选择 Mini-Go 的验证范围，定位 CI、生成漂移、race、fuzz 或偶发失败，核对工具链升级影响。
---

# 重放首个失败阶段

按[工作流](../../../.github/workflows/)和[环境准备](../../../.github/scripts/setup.sh)还原输入，在原约束下重放最小目标。修复后复验原命令与[受影响的消费端](../../../DEVELOPMENT.md#日常工作流)。

- 生成漂移先核对编译器标识与清单摘要。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)重建后检查格式化是否改写生成文件，并确认消费端实际加载的 CLI、SDK 或 Worker。
- 时序失败保留种子与并发条件，用事件或屏障复现。严格期限测试避开并行构建。
- fuzz 用 `go test <包> -run '^Fuzz名称$/^种子$'` 重放，再限时变异单个目标。复验 CI 分片时沿用原提交和 `FUZZ_SHARD`，用 `make fuzz-list` 核对范围。
- 工具链问题分开检查[宿主 Go](../../../.go-version)、[模块最低版本](../../../go.mod)、lint 的构建版本和环境覆盖。[语言差分](../../../scripts/language-oracle.sh)与[标准库同步](../minigo-stdlib/SKILL.md#同步上游)独立选版。
- CI 跳过作业或发布时核对[比较基线](../../../.github/scripts/changes.mjs)、[文件分类](../../../scripts/documentation.mjs)和[已发布版本](../../../.github/scripts/release-plan.mjs)。用 Git 夹具、模拟注册表或[本地验包](../../../DEVELOPMENT.md#ci-与发布)复验。
