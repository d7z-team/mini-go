# Mini-Go

[English](./README.md)

[![CI][ci-badge]][ci]

Mini-Go 是使用 Go 风格语法的嵌入式脚本引擎。Go 应用直接编译并运行脚本，Rust 应用执行同一字节码，
TypeScript 运行时支持浏览器和 Node.js。`mini-go` CLI 可直接运行 `.mgo` 文件。

## 主要能力

- 支持泛型、闭包、channel、反射和嵌入资源的 Go 风格语言。
- 每个实例拥有独立的 VM 状态，支持取消、资源限制、观测和热更新。
- 宿主能力，以及 Go、Mini-Go、Rust 和 TypeScript MRPC 生成代码。
- 共用字节码契约的 Go、Rust 和 TypeScript 运行时。
- 格式化、LSP、DAP、缓存和 VS Code 扩展。

Mini-Go 随附选用的 Go 标准库源码和自身扩展。移植 Go 包前，请核对
[支持的语法](./USAGE.md#go-源码语义)、[可用 API](./docs/reference/README.md) 和[宿主要求](./USAGE.md#宿主能力)。

## 快速开始

使用 Go 1.26 或更新版本安装 CLI。

```bash
go install github.com/d7z-team/mini-go/cmd/mini-go@latest
```

将以下程序保存为 `hello.mgo`。

```go
package main

func main() {
	println("Hello, Mini-Go!")
}
```

检查并运行脚本。

```bash
mini-go check hello.mgo
mini-go run hello.mgo
```

源码使用 `.mgo`，测试使用 `_test.mgo`。CLI 根据程序和导入的包自动启用标准[宿主能力](./USAGE.md#宿主能力)，适合运行可信脚本。
在源码仓库中可从 [hello.mgo](./examples/basics/hello.mgo) 开始，或用 `make test-examples` 运行所有示例。

## 嵌入应用

Go 应用可以复用 `Program` 创建多个实例。各实例拥有独立的全局变量和任务，在宿主进程内执行。
宿主决定向脚本开放哪些服务。

Rust、Node.js 和浏览器可加载 `mini-go build -o program.json hello.mgo` 导出的执行镜像。
发布快照版本的最后七位是 Git 提交短哈希。请使用对应提交构建的编译器和运行时。

| 环境 | 安装 | 接入入口 |
| --- | --- | --- |
| Go | `go get github.com/d7z-team/mini-go` | [完整 Go 示例](./USAGE.md#完整嵌入示例) |
| Rust 原生 | [`mini-go` crate](https://crates.io/crates/mini-go) | [Rust 运行时](./playground/runtime-rust/README.md) |
| 浏览器与 Node.js | `npm install --save-exact @d7z-team/mini-go@git` | [TypeScript 运行时](./playground/runtime-typescript/README.md) |

## 文档

| 任务 | 指南 |
| --- | --- |
| 嵌入 Go 或使用 CLI | [Go 与 CLI 使用指南](./USAGE.md) |
| 定义和接入 RPC 服务 | [RPC 指南](./RPC.md) |
| 配置编辑器 | [VS Code 扩展](./vscode-ext/README.md) |
| 理解组件边界 | [架构](./ARCHITECTURE.md) |
| 构建、测试、诊断和发布 | [开发指南](./DEVELOPMENT.md) |

## 许可证

项目使用 [MIT License](./LICENSE)。从 Go 标准库移植的源码保留原版权声明，适用
[Go 许可证](./stdlib/LICENSE_GO)。

[ci-badge]: https://github.com/d7z-team/mini-go/actions/workflows/publish.yml/badge.svg
[ci]: https://github.com/d7z-team/mini-go/actions/workflows/publish.yml
