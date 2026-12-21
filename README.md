# Mini-Go

[简体中文](./README_zh.md)

[![CI][ci-badge]][ci]

Mini-Go is an embeddable scripting engine with Go-like syntax. Go applications compile and run
scripts directly, Rust applications execute the same bytecode, and the TypeScript runtime supports
browsers and Node.js. The `mini-go` CLI runs `.mgo` files directly.

## Highlights

- Go-like language with generics, closures, channels, reflection, and embedded resources.
- Independent VM state per instance, with cancellation, resource limits, observability, and hot patching.
- Host capabilities and generated Go, Mini-Go, Rust, and TypeScript MRPC bindings.
- Go, Rust, and TypeScript runtimes backed by the same bytecode contract.
- Formatting, LSP, DAP, caching, and a VS Code extension.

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
[host capabilities](./USAGE.md#宿主能力) based on the program and its imports. Run trusted scripts with it.
In a source checkout, start with [hello.mgo](./examples/basics/hello.mgo) or run all examples with `make test-examples`.

## Embed in an application

Go applications can reuse a `Program` across instances. Each instance has its own globals and tasks
and runs in the host process. The host chooses which services to expose to scripts.

For Rust, Node.js, and browsers, export an execution image with `mini-go build -o program.json hello.mgo`.
Use a compiler built from the commit identified by the runtime version. The final seven characters
of a published snapshot version are the abbreviated Git commit ID.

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
