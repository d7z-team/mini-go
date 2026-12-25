# Mini-Go

[简体中文](./README_zh.md)

[![CI][ci-badge]][ci]

Mini-Go is an embeddable scripting engine with Go-like syntax. Compile scripts in Go and run the
same bytecode in Go, native Rust, browsers, and Node.js. The `mini-go` CLI runs `.mgo` files directly.

## Highlights

- Generics, closures, channels, reflection, and embedded resources.
- Independent VM state per instance, with cancellation, resource limits, observability, and hot patching.
- Host capabilities and generated Go, Mini-Go, Rust, and TypeScript MRPC bindings.
- Formatting, caching, LSP and DAP servers, and a VS Code extension for navigation, testing, and source debugging.

Mini-Go ships selected Go standard library sources and its own extensions.
When porting a package, check the [supported language features](./USAGE.md#go-源码语义),
[available APIs](./docs/reference/README.md), and [host requirements](./USAGE.md#宿主能力).

## Quick start

Install the CLI with Go 1.26 or later.

```bash
go install github.com/d7z-team/mini-go/cmd/mini-go@latest
```

Save this program as `hello.mgo`.

```go
package main

func main() {
	println("Hello, Mini-Go!")
}
```

Check and run the script.

```bash
mini-go check hello.mgo
mini-go run hello.mgo
```

Use `.mgo` for sources and `_test.mgo` for tests. The CLI enables standard
[host capabilities](./USAGE.md#宿主能力) based on the program and its imports.
On Unix, scripts, tests, and debug targets can [run local commands](./USAGE.md#外部命令)
with your account’s privileges by default. Only run code you trust.
In a source checkout, start with [hello.mgo](./examples/basics/hello.mgo),
browse [examples by topic](./examples/README.md), or run them all with `make test-examples`.

## Embed in an application

Go applications can reuse a `Program` across instances. Each instance has its own globals and tasks
and runs in the host process. The host chooses which services to expose to scripts.
By default, embedded `time.Now()` reports the Unix epoch plus elapsed instance time.
The CLI enables the [local clock](./USAGE.md#实例时钟).
[Extensions](./USAGE.md#标准库与第三方扩展) can supply source code, host services, and [VM instructions](./USAGE.md#依赖库指令).
The [byte search example](./examples/asm/index_byte.mgo) uses `asm.Has` to choose between a standard instruction and a source fallback.

For Rust, Node.js, and browsers, export an execution image with `mini-go build -o program.json hello.mgo`.
Use a compiler built from the same commit as the runtime. In published snapshots, the seven characters
after `.g` identify that commit.

| Environment | Install | Start here |
| --- | --- | --- |
| Go | `go get github.com/d7z-team/mini-go` | [Complete Go example](./USAGE.md#完整嵌入示例) |
| Native Rust | [`mini-go` crate][crate-runtime] | [Rust runtime][rust-runtime] |
| Browser and Node.js | `npm install --save-exact @d7z-team/mini-go@git` | [TypeScript runtime][typescript-runtime] |

## Documentation

The detailed guides below are written in Chinese.

| Task | Guide |
| --- | --- |
| Embed in Go or use the CLI | [Go and CLI guide](./USAGE.md) |
| Define and connect RPC services | [RPC guide](./RPC.md) |
| Configure the editor | [VS Code extension](./vscode-ext/README.md) |
| Understand component boundaries | [Architecture](./ARCHITECTURE.md) |
| Build, test, diagnose, or release | [Development guide](./DEVELOPMENT.md) |

## License

Mini-Go uses the [MIT License](./LICENSE). Ported Go standard-library sources retain their original
copyright notices and use the [Go license](./stdlib/LICENSE_GO).

[rust-runtime]: ./playground/runtime-rust/README.md
[typescript-runtime]: ./playground/runtime-typescript/README.md
[crate-runtime]: https://crates.io/crates/mini-go
[ci-badge]: https://github.com/d7z-team/mini-go/actions/workflows/publish.yml/badge.svg
[ci]: https://github.com/d7z-team/mini-go/actions/workflows/publish.yml
