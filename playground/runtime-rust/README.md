# Mini-Go Rust Runtime

Rust 运行时加载 Mini-Go 编译器导出的执行镜像，支持宿主 FFI、资源限制、调试和热更新。
浏览器和 Node.js 使用 [TypeScript runtime](../runtime-typescript/README.md)。

## 安装与快速开始

从 [crates.io](https://crates.io/crates/mini-go/versions) 选择快照版本，替换下方的 `<snapshot-version>`。
版本中 `.g` 后的七位是 Git 提交短哈希，导出镜像时使用该提交构建的 Go CLI。

```toml
[dependencies]
mini-go = "=<snapshot-version>"
```

在仓库根目录运行预编译示例。

```bash
cargo run --locked --manifest-path playground/runtime-rust/Cargo.toml --example precompiled -- \
  playground/runtime-rust/examples/blocks/arithmetic.json 10
```

示例返回 `55`。导出自己的程序见 [Go CLI](../../USAGE.md#导出执行镜像)，加载镜像、执行与关闭见[原生使用指南](USAGE.md)。

## 功能开关

| Feature | 内容 |
| --- | --- |
| 默认 | VM、镜像加载、执行、调试和热更新 |
| `dap` | 原生 DAP 调试会话 |
| `dap-stdio` | 启用 `dap` 并提供 Tokio 流适配 `DebugSession::serve` |
| `rpc` | provider、client、Router、Endpoint 和 FFI host |
| `rpc-gateway` | WebSocket/TLS、Unix socket、认证和服务发布 |
| `stdlib-host` | console、environment 和内存文件系统；同时启用 `rpc` |

跨语言调用见 [RPC 指南](../../RPC.md#rust)，仓库构建与验证见[开发指南](../../DEVELOPMENT.md#日常工作流)。

本 crate 使用仓库 MIT 许可证。移植的 Go 算法保留 [Go License](LICENSE-Go)。
