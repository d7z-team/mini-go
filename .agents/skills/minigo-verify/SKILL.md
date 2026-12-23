---
name: minigo-verify
description: 选择 Mini-Go 的验证范围，排查 CI、fuzz、race、生成漂移或偶发失败，以及升级构建工具链时使用。
---

# 定位验证失败

按[验证矩阵](../../../DEVELOPMENT.md#日常工作流)选范围，用 [Makefile](../../../Makefile) 和[工作流](../../../.github/workflows/)还原命令、环境和顺序。只分析时先读首个失败阶段与日志，估算目标数和耗时。

- 准备或生成失败时，核对提交、工作树、工具链下载输出、缓存、编译器标识与镜像摘要。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)区分补齐本地产物与更新生成输入。
- 时序不稳定时，保留种子和并发条件，区分协议保证与调度偶然性。用事件或屏障复现，严格期限测试避开并行构建。
- 复现 fuzz 失败时，先用 `make fuzz-list` 配合 `FUZZ_PACKAGES`、`FUZZ_PATTERN` 估算规模。复现 CI 分片时沿用原提交和 `FUZZ_SHARD`。先用 `go test <包> -run '^Fuzz名称/种子$'` 重放，再限时变异单个目标。
- 升级宿主工具链时，以 [.go-version](../../../.go-version) 为准，核对环境覆盖、[最低版本](../../../go.mod)、lint 的构建版本和 CI setup。差分语料和标准库参考独立选版。
- 排查 CI 跳过作业或发布时，核对 [PR 与成功基线](../../../.github/scripts/changes.mjs) 和[已发布版本](../../../.github/scripts/release-plan.mjs)。用本地 Git 夹具、模拟注册表或[本地验包](../../../DEVELOPMENT.md#ci-与发布)复验。

在原约束下复现最小目标，修复后重跑原失败命令和受影响的消费端。
