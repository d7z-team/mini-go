---
name: minigo-rpc
description: 处理 Mini-Go 的 FFI 调用、MRPC 契约与生成绑定、Endpoint 分片和顺序、Router、Gateway 或跨语言 RPC 互操作时使用。
---

# 沿调用生命周期定位

用[公开契约](../../../RPC.md)和[共享输入](../../../testdata/README.md#rpc-与宿主)找出首个分歧。先确定是否涉及编码、消息传输、调用调度或资源决定，再选择验证路径。

- 修改 [MRPC 生成](../../../tooling/mrpc/)时核对契约身份、方法槽位、类型表与交付方式。检查 Go、Mini-Go、Rust 和 TypeScript 绑定及原子写入。区分 bytestring、可空字节切片与文本。
- 编码变更分别核对[值编码](../../../rpc/value_codec.go)、[已编码载荷](../../../rpc/encoded.go)、FFI envelope 与 Endpoint 分帧。复制前检查大小，分配前检查元素和深度。保留错误 headers、trailers 与 context 对缺失组的补充。
- 顺序问题分开观察请求首片、片段交错、handler 调度和结果完成。只断言协议保证的顺序，用可控屏障代替 Sleep。核对数据与控制消息的推进、credit 交接和断线后的预算归还。
- FFI 完成经所属实例交付。按方法区分 Final 与 Provisional，逐一追踪接收、丢弃、解码失败、取消、迟到回复和租约到期。每个未交付资源都有唯一清理方。
- 发布替换检查路由快照、新旧 binding 和 resource 归属，排空期间验证决定、释放、续租仍可完成。Worker 跨线程传递时检查输入、metadata 和 provider 的释放。

在仓库根按[验证矩阵](../../../DEVELOPMENT.md#日常工作流)选取目标。单端时序问题先跑对应包和 race。改动共享契约时核对版本域、[wire 语料](../../../testdata/rpc/wire/)和绑定，生成后分别验证 Go/Rust 互操作与 TypeScript SDK。
