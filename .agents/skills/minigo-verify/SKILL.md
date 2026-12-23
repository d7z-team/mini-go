---
name: minigo-verify
description: 选择 Mini-Go 的验证范围，排查 CI、fuzz、race、生成漂移或偶发失败，以及升级构建工具链时使用。
---

# 定位验证失败

按[验证矩阵](../../../DEVELOPMENT.md#日常工作流)选范围，从[工作流](../../../.github/workflows/)和[环境准备](../../../.github/scripts/setup.sh)还原首个失败阶段。先看日志和规模，在原约束下重放最小目标，修复后复验原命令与消费端。

- 生成漂移先核对提交、编译器标识与清单摘要。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)选择补齐镜像或更新派生物。
- 时序失败保留种子和并发条件，区分协议保证与调度偶然性。用事件或屏障复现，严格期限测试避开并行构建。
- fuzz 先用 `go test <包> -run '^Fuzz名称/种子$'` 重放，再限时变异单个目标。复验 CI 分片时沿用原提交和 `FUZZ_SHARD`，用 `make fuzz-list` 核对范围。
- 升级宿主 Go 时核对 [.go-version](../../../.go-version)、[最低版本](../../../go.mod)、环境覆盖和 lint 的构建版本。语言差分与[标准库同步](../minigo-stdlib/SKILL.md#同步上游)独立选版。
- CI 跳过作业或发布时核对[比较基线](../../../.github/scripts/changes.mjs)和[已发布版本](../../../.github/scripts/release-plan.mjs)。用 Git 夹具、模拟注册表或[本地验包](../../../DEVELOPMENT.md#ci-与发布)复验。
