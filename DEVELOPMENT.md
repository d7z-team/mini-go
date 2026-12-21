# 开发指南

在仓库根执行命令。`make help` 列出目标，组件职责见[架构](ARCHITECTURE.md)，应用接入见[使用指南](USAGE.md)。

## 开发环境

准备 Git、GNU Make、Bash 4+、ripgrep、`sha256sum` 和 [Go](.go-version)。
完整验证还需要 [Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](.node-version) 和 npm。
首次运行时允许 Go 下载[语言差分](testdata/syntax/oracle/README.md)所需的工具链。

```bash
make deps
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
make check
```

## 日常工作流

先测改动的包，例如 `go test ./rpc/...`。涉及生成输入时，先[更新派生物](#生成与派生物)再测消费端。

| 变更 | 验证入口 |
| --- | --- |
| 文档与[仓库技能](.agents/skills/) | `make check-docs` 并试运行改动的示例 |
| Go、Mini-Go、MRPC | `make fmt lint test build`，CLI 和示例加跑 `make test-examples` |
| 语言语义 | `make test-language-oracle` |
| Rust | `make fmt-rust lint-rust test-rust` |
| TypeScript | `make fmt-typescript test-typescript` |
| 跨端 RPC | 各端测试加 `make test-interop` |
| 编辑器、构建与 CI 脚本 | `make test-vscode`、`make test-scripts` |

`make check` 串行运行常规检查。格式化、生成、race、持续 fuzz 和验包单独执行。
并发和资源回收改动加跑 `make race TEST_PACKAGES='./rpc/...'`，包路径按需替换。
用 `make fuzz-list` 选目标，`make fuzz` 的 `FUZZTIME` 按目标计算。

## 生成与派生物

| 需要更新的内容 | 命令 |
| --- | --- |
| 本地测试镜像，按已提交的[清单](testdata/runtime/manifest.json)校验 | `make artifacts` |
| 编译器、字节码、标准库、MRPC 和[共享输入](testdata/README.md)的派生物 | `make generate`，顺序见 [generate.go](generate.go) |
| 标准库公开声明与注释对应的[参考文档](docs/reference/README.md) | `make doc` |

## 标准库同步

修改[上游选择或补丁](stdlib/upstream/)后运行 `GOTOOLCHAIN=go1.27.5 go run ./cmd/mini-go-dev stdlib-sync`，
核对[受管源码](stdlib/upstream/files.sha256)和[许可证](stdlib/LICENSE_GO)。同包的本地适配独立维护。

[参考版本、包范围或快照格式](cmd/mini-go-dev/core_api.go)变化时，运行
`GOTOOLCHAIN=go1.27.5 GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`。

## 缓存与性能

日常复用[编译缓存](USAGE.md#编译缓存)，冷启动和故障注入指定独立的 `MINIGO_CACHE`。
`make clean` 清理 `bin/`、`build/` 和 Go 覆盖率文件，`make cache-clean` 清理编译缓存。
格式变化时核对 [CI 缓存键与恢复前缀](.github/workflows/publish.yml)。基准与采样见[性能测量](.agents/skills/minigo-perf/SKILL.md)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业，[持续 fuzz](.github/workflows/fuzz.yml)独立运行。
推送 main 后由[发布计划](.github/scripts/release-plan.mjs)判断是否发布 Rust 和 npm 快照。

本地验包使用完整 Git 历史和干净工作树，执行 `make release-package release-verify`。
产物默认写入 `build/release/`，自定义 `RELEASE_OUTPUT` 时请指定专用目录。验证本地修改可加 `RELEASE_FLAGS=--allow-dirty`。
