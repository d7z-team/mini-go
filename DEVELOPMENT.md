# 开发指南

在仓库根执行命令。`make help` 列出目标，组件职责见[架构](ARCHITECTURE.md)，应用接入见[使用指南](USAGE.md)。

## 开发环境

准备 Git、GNU Make、Bash 4+、ripgrep、`sha256sum` 和 [Go](.go-version)。完整检查还需要
[Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](.node-version) 和 npm。
首次运行[语言差分](testdata/syntax/oracle/README.md)时 Go 会按需下载工具链。

```bash
make deps
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
make check
```

## 日常工作流

先测改动的包，再按需[更新派生物](#生成与派生物)并验证消费端。`make check` 覆盖下表的常规检查，格式化和生成单独执行。

| 变更 | 格式化 | 常规检查 |
| --- | --- | --- |
| 文档与[仓库技能](.agents/skills/) | | `make check-docs`，另试运行改动的示例 |
| Go、Mini-Go、MRPC | `make fmt` | `make lint test build test-examples` |
| 语言语义 | | `make test-language-oracle` |
| Rust | `make fmt-rust` | `make lint-rust test-rust` |
| TypeScript | `make fmt-typescript` | `make test-typescript`（含 lint） |
| 跨端 RPC | | 各端测试加 `make test-interop` |
| 编辑器、构建与 CI 脚本 | | `make test-vscode test-scripts` |

并发或资源回收改动按包加跑 `make race TEST_PACKAGES='./rpc/...'`。fuzz 选取与故障定位见[验证流程](.agents/skills/minigo-verify/SKILL.md)。

## 生成与派生物

- 缺少本地测试镜像时，用 `make artifacts` 按[清单](testdata/runtime/manifest.json)补齐。
- 修改[生成输入](generate.go)后运行 `make fmt generate`。`compiler/`、`runtime/bytecode/` 的非测试源码及根目录的 `go.mod`、`go.sum` 都参与计算[编译器标识](cmd/mini-go-dev/compiler_identity.go)。
- 标准库公开声明或注释变化后，用 `make doc` 更新[参考文档](docs/reference/README.md)。上游源码与 API 快照见[标准库同步](.agents/skills/minigo-stdlib/SKILL.md#同步上游)。

## 缓存与性能

日常复用[编译缓存](USAGE.md#编译缓存)，冷启动和故障注入指定独立的 `MINIGO_CACHE`。
缓存格式变更时核对 [CI 缓存键](.github/workflows/publish.yml)。

Go 基准用 `go test -run '^$' -bench . ./runtime`，其他后端用 `make bench-rust` 或 `make bench-typescript`。采样与对照见[性能测量](.agents/skills/minigo-perf/SKILL.md)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业，[持续 fuzz](.github/workflows/fuzz.yml)独立运行。
推送 main 后由[发布计划](.github/scripts/release-plan.mjs)决定是否发布 Rust 和 npm 快照。

本地验包需要完整 Git 历史。执行 `make release-package release-verify`，验证未提交修改时加 `RELEASE_FLAGS=--allow-dirty`。
产物默认写入 `build/release/`，自定义 `RELEASE_OUTPUT` 时请指定专用目录。
