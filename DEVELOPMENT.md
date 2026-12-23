# 开发指南

## 开发环境

准备 Git、GNU Make、Bash 4+、ripgrep、`sha256sum` 和 [Go](.go-version)。完整检查还需要
[Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](.node-version) 和 npm。
[语言差分](testdata/syntax/oracle/README.md)按语料另选 Go 工具链。CI 环境见[准备脚本](.github/scripts/setup.sh)。

```bash
make deps
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
make check
```

## 日常工作流

在仓库根执行 `make help` 查看目标。先测所属包，按需格式化和[生成](#生成与派生物)，再验证消费端。
`make check` 包含下表的检查。文档示例单独试跑。

| 改动 | 检查 |
| --- | --- |
| 文档与[技能](.agents/skills/) | `make check-docs` |
| Go、Mini-Go、MRPC | `make lint test build test-examples` |
| 语言语义 | `make test-language-oracle` |
| Rust | `make lint-rust test-rust` |
| TypeScript | `make test-typescript`（含 lint） |
| 跨端 RPC | 各端测试加 `make test-interop` |
| LSP、DAP、VS Code | `make test-vscode`（含 VSIX 打包） |
| 构建与 CI 脚本 | `make test-scripts` |

三端格式化用 `make fmt fmt-rust fmt-typescript`。并发或资源回收改动按包加跑 `make race TEST_PACKAGES='./rpc/...'`。fuzz 与故障定位见[验证流程](.agents/skills/minigo-verify/SKILL.md)。

## 生成与派生物

- 本地缺少测试镜像时，运行 `make artifacts` 按[已提交的清单](testdata/runtime/manifest.json)补齐。
- [生成输入](generate.go)变化后运行 `make fmt generate`。Go 模块文件、`compiler/` 和 `runtime/bytecode/` 下的非测试源码都会影响[编译器标识](cmd/mini-go-dev/compiler_identity.go)和镜像。
- 标准库公开声明或注释变化后，用 `make doc` 更新[参考文档](docs/reference/README.md)。上游源码与 API 快照见[标准库同步](.agents/skills/minigo-stdlib/SKILL.md#同步上游)。

## 缓存与性能

日常复用[编译缓存](USAGE.md#编译缓存)，冷启动和故障注入指定独立的 `MINIGO_CACHE`。缓存格式变更时核对 [CI 缓存键](.github/workflows/publish.yml)。基准与消融见[性能测量](.agents/skills/minigo-perf/SKILL.md)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业，[持续 fuzz](.github/workflows/fuzz.yml)独立运行。推送 main 后由[发布计划](.github/scripts/release-plan.mjs)决定是否发布 Rust 和 npm 快照。

本地验包需要完整 Git 历史。执行 `make release-package release-verify`，验证未提交修改时加 `RELEASE_FLAGS=--allow-dirty`。产物默认写入 `build/release/`，自定义 `RELEASE_OUTPUT` 时使用专用目录。
