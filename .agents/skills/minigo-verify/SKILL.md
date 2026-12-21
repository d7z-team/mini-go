---
name: minigo-verify
description: 为 Mini-Go 选择验证范围，排查 CI、fuzz、race、生成漂移或偶发失败，以及升级构建工具链时使用。
---

# 定位验证失败

在仓库根执行命令。用[验证矩阵](../../../DEVELOPMENT.md#日常工作流)选范围，用 [Makefile](../../../Makefile) 和[工作流](../../../.github/workflows/)还原实际命令、环境和顺序。

1. 记录提交、工作区差异、首个失败阶段、输入、原始日志和退出码。用户要求先分析时，先查作业条件与失败位置，估算目标数和耗时。
2. 区分准备失败、执行失败和断言差异。核对工具链下载与程序输出通道、缓存目录、identity 和镜像摘要。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)区分补齐本地产物与更新生成输入。
3. 在原约束下复验最小目标。偶发失败保留失败种子和并发条件，比较协议保证的顺序与实际调度顺序。用事件或屏障控制时序。严格期限测试避开并行构建。
4. 修复后重跑原失败命令，按影响补消费端测试。报告首次失败、依据、复验范围及未验证部分，保留原期限、预算和断言力度。

## 按任务选择

- fuzz 先用 `make fuzz-list` 配合 `FUZZ_PACKAGES`、`FUZZ_PATTERN` 计算规模。复现 CI 分片时沿用原提交和 `FUZZ_SHARD`。先用 `go test <包> -run '^Fuzz名称/种子$'` 重放，再对单个目标限时变异。失败样本保留在 Go testing 输出的位置。
- 宿主版本由 [.go-version](../../../.go-version) 提供。检查环境覆盖、[最低版本](../../../go.mod)、lint 的构建版本和 CI setup。差分工具链、历史语料和标准库参考独立选择。
- CI 跳过逻辑核对 [PR 与成功基线](../../../.github/scripts/changes.mjs) 和[已发布版本](../../../.github/scripts/release-plan.mjs)。用 `make test-scripts` 检查本地 Git 夹具与模拟注册表。需要核验实际包时走[本地验包](../../../DEVELOPMENT.md#ci-与发布)。
