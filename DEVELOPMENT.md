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

先测改动的包。修改生成输入时，先[更新派生物](#生成与派生物)再测消费端。
`make check` 覆盖下表的常规检查。格式化、生成、race、持续 fuzz 和验包单独执行。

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

- `make artifacts` 按[已提交的清单](testdata/runtime/manifest.json)准备本地测试镜像。
- `make generate` 按 [generate.go](generate.go) 更新绑定、契约与[共享测试数据](testdata/README.md)。
- `make doc` 从标准库公开声明和注释生成[参考文档](docs/reference/README.md)。

## 标准库同步

调整[上游选择或补丁](stdlib/upstream/)后运行 `GOTOOLCHAIN=go1.27.5 go run ./cmd/mini-go-dev stdlib-sync`。
仅在[参考 API 范围或格式](cmd/mini-go-dev/core_api.go)变化时运行
`GOTOOLCHAIN=go1.27.5 GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`。
适配与校验见[标准库流程](.agents/skills/minigo-stdlib/SKILL.md)。

## 缓存与性能

日常复用[编译缓存](USAGE.md#编译缓存)，冷启动和故障注入指定独立的 `MINIGO_CACHE`。
缓存格式变更时核对 [CI 缓存键](.github/workflows/publish.yml)。基准与采样见[性能测量](.agents/skills/minigo-perf/SKILL.md)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业，[持续 fuzz](.github/workflows/fuzz.yml)独立运行。
推送 main 后由[发布计划](.github/scripts/release-plan.mjs)决定是否发布 Rust 和 npm 快照。

本地验包需要完整 Git 历史。执行 `make release-package release-verify`，验证未提交修改时加 `RELEASE_FLAGS=--allow-dirty`。
产物默认写入 `build/release/`，自定义 `RELEASE_OUTPUT` 时请指定专用目录。
