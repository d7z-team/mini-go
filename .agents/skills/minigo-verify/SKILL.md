---
name: minigo-verify
description: 选择 Mini-Go 验证范围，排查 CI、生成物、文档校验、race、fuzz、工具链与发布问题。
---

# 重放首个失败阶段

按[工作流](../../../.github/workflows/)和[环境脚本](../../../.github/scripts/setup.sh)还原输入，保留原约束。先复现最小目标，修复后重跑原命令和[受影响的消费端](../../../DEVELOPMENT.md#日常工作流)。

- 标识不匹配时，逐一核对镜像、源码和进程实际加载的 CLI、SDK 或 Worker。按[生成规则](../../../DEVELOPMENT.md#生成与派生物)重建对应产物。
- 时序失败保留种子与并发条件，用事件或屏障复现。覆盖率失败还要对照子进程环境和标准流。严格期限测试避开并行构建。
- fuzz 先重放失败种子，再限时变异单个目标。复验 [CI 分片](../../../scripts/fuzz.sh)时保留原提交和 `FUZZ_SHARD`，用 `make fuzz-list` 核对范围。
- 工具链对照 [Makefile](../../../Makefile)、环境覆盖和 lint 构建版本。[语言差分](../../../scripts/language-oracle.sh)与标准库同步各自选版。
- CI 范围核对[比较基线](../../../.github/scripts/changes.mjs)和[文件分类](../../../scripts/documentation.mjs)。发布核对[发布计划](../../../.github/scripts/release-plan.mjs)、安装后的入口和文档链接。
