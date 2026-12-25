# Mini-Go

[English](./README.md)

[![CI][ci-badge]][ci]

Mini-Go 是使用 Go 风格语法的嵌入式脚本引擎。Go 编译器生成的线性寄存器字节码可在 Go、原生 Rust、
浏览器和 Node.js 中执行。也可以用 `mini-go` CLI 直接运行 `.mgo` 文件。

## 主要能力

- 支持泛型、闭包、channel、反射和嵌入资源。
- 每个实例拥有独立的 VM 状态，支持取消、资源限制、观测和热更新。
- 可配置宿主能力，支持生成 Go、Mini-Go、Rust 和 TypeScript 的 MRPC 绑定。
- 格式化、缓存、LSP 与 DAP 服务，以及支持导航、测试和源码调试的 VS Code 扩展。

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

源码使用 `.mgo`，测试使用 `_test.mgo`。CLI 根据程序和导入的包自动启用标准[宿主能力](./USAGE.md#宿主能力)。
在 Unix 上，脚本、测试和调试目标默认可用当前用户的权限[运行本地命令](./USAGE.md#外部命令)。请只运行可信代码。
在源码仓库中可从 [hello.mgo](./examples/basics/hello.mgo) 开始，[按主题浏览示例](./examples/README.md)，或用 `make test-examples` 运行所有示例。

## 嵌入应用

Go 应用可以复用 `Program` 创建多个实例。各实例拥有独立的全局变量和任务，在宿主进程内执行。
宿主决定向脚本开放哪些服务。嵌入时 `time.Now()` 默认返回 Unix 纪元加实例已运行时间，CLI 启用[本地时钟](./USAGE.md#实例时钟)。
[扩展](./USAGE.md#标准库与第三方扩展)可提供源码、宿主服务和 [VM 指令](./USAGE.md#依赖库指令)。
[字节查找示例](./examples/asm/index_byte.mgo)用 `asm.Has` 在标准指令和源码回退之间选择。

Rust、Node.js 和浏览器可加载 `mini-go build -o program.json hello.mgo` 导出的执行镜像。
请使用同一提交构建的编译器和运行时。发布快照版本中 `.g` 后的七位是该提交的短哈希。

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
