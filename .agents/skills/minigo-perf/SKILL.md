---
name: minigo-perf
description: 设计 Mini-Go 消融实验，比较编译缓存、编辑器或 VM 优化，定位 CPU 和内存开销时使用。
---

# 建立可重复对照

1. 明确待验证的机制、工作负载、正确结果和主要指标。保存基线差异、命令、环境和[缓存状态](../../../DEVELOPMENT.md#缓存与性能)。一次只变一个机制。
2. 选取对应包的 Go 基准，如 `go test -run '^$' -bench . -benchmem ./runtime`。其他后端用 `make bench-rust` 或 `make bench-typescript`。执行器复用同一镜像，编译优化使用等价源码。分开冷启动与热调用。
3. 避开并行构建与严格期限测试。预热后交替串行采样多轮，报告波动。用 pprof 或对应后端的 profiler 定位热点，单独记录采样开销。
4. 按假设补充证据。增量分析看重查和复用范围，执行看逻辑步数与派发，内存区分[客体计费](../../../runtime/bytecode/storage_cost.go)、宿主堆和进程 RSS。复验结果与资源终态，限定结论适用的后端和负载。
