---
name: minigo-perf
description: 设计 Mini-Go 消融实验、衡量编译缓存或 VM 优化的收益，定位编辑器、编译和执行时的 CPU 与内存开销。
---

# 建立可重复对照

- 固定输入、可观察结果和主要指标。对未提交优化，以当前工作树为基线，每次只关闭一项机制，核对输出和资源终态。
- 比较执行器时固定镜像。若[编译器标识](../../../DEVELOPMENT.md#生成与派生物)不同，各自从同一源码重建，分开报告代码生成和执行差异。
- 分开冷启动与热调用。冷缓存用独立的 [`MINIGO_CACHE`](../../../USAGE.md#编译缓存)，热缓存确认命中。缓存格式变动时核对 [CI 缓存键](../../../.github/workflows/publish.yml)。
- 选所属包的 Go 基准、`make bench-rust` 或 `make bench-typescript`。避开并行构建与严格期限测试，预热后交替串行采样，报告波动。单独采集 profile 定位热点。
- 增量分析看重查和复用范围，执行看逻辑步数与派发，内存区分[客体计费](../../../runtime/bytecode/storage_cost.go)、宿主堆和进程 RSS。分别报告局部与端到端结果。
