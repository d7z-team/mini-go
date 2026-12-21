# 开发指南

在仓库根执行命令。`make help` 列出可用目标，组件归属见[架构](ARCHITECTURE.md)，应用接入见[使用指南](USAGE.md)。

## 开发环境

准备 Git、GNU Make、Bash 4+、ripgrep 和 `sha256sum`。Go 构建沿用 [.go-version](.go-version)，
[语言差分](testdata/syntax/oracle/README.md)和[标准库同步](#标准库同步)各自指定参考版本。
完整验证还需要 [Rust](playground/runtime-rust/Cargo.toml)（含 rustfmt、Clippy）、[Node.js](.node-version) 和 npm。

首次完整验证时安装依赖、浏览器并准备本地镜像。

```bash
make deps
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
make check
```

## 日常工作流

先跑受影响包的测试，例如 `go test ./rpc/...`。修改生成输入时，先[更新派生物](#生成与派生物)再验证消费端。

| 变更 | 验证入口 |
| --- | --- |
| 文档与[仓库技能](.agents/skills/) | `make check-docs`，试运行改动的示例 |
| Go、Mini-Go 与宿主契约 | `make fmt lint test build`，CLI 和示例加跑 `make test-examples` |
| 并发、取消与资源回收 | 对相关包运行 `make race TEST_PACKAGES='./rpc/...'` |
| 语言语义 | `make test-language-oracle`，可用 `ORACLE=valid/control_headers.mgo` 定位单例 |
| Rust | `cargo fmt --all --manifest-path playground/runtime-rust/Cargo.toml`，再跑 `make lint-rust test-rust` |
| TypeScript | `npm --prefix playground/runtime-typescript run format`，再跑 `make test-typescript` |
| 跨端 RPC | 各端测试加 `make test-interop` |
| 编辑器、构建与 CI 脚本 | `make test-vscode`、`make test-scripts` |

`make check` 串行运行常规检查。格式化、生成、race、持续 fuzz 和[本地验包](#ci-与发布)单独执行。
用 `make fuzz-list` 选择目标，例如 `make fuzz FUZZ_PACKAGES=./rpc FUZZ_PATTERN=Endpoint FUZZTIME=10s`，时限按目标计算。

单包测试留在所属包，跨组件行为放在 [integrations](integrations/)，多端复用[共享输入](testdata/README.md)并独立断言。

## 生成与派生物

- 本地缺少测试镜像时运行 `make artifacts`，按已提交的清单校验。
- 编译器、字节码、标准库或 MRPC 契约变化时，修改源模型并运行 `make generate`。生成顺序见 [generate.go](generate.go)。
- 标准库公开声明或注释变化时，另用 `make doc` 更新[参考文档](docs/reference/README.md)。
- 核对新增文件和生成差异。修改格式时一并检查版本、缓存身份、调试符号和各端加载行为。

## 标准库同步

[受管源码](stdlib/upstream/files.sha256)来自[上游选择与补丁](stdlib/upstream/)，本地适配在同包独立维护。
修改选择或补丁后使用[参考版本](cmd/mini-go-dev/core_api.go)同步，核对源码和[许可证](stdlib/LICENSE_GO)。

```bash
GOTOOLCHAIN=go1.27.5 go run ./cmd/mini-go-dev stdlib-sync
```

仅在参考版本或包范围变化时，用 `GOTOOLCHAIN=go1.27.5 GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot` 更新 API 快照。

## 缓存与性能

日常复用[编译缓存](USAGE.md#编译缓存)。冷启动和故障注入使用独立的 `MINIGO_CACHE`。
`make clean` 清理构建产物，`make cache-clean` 清理编译缓存。
使用 Go benchmark、`make bench-rust` 或 `make bench-typescript`，采样方法见[性能测量](.agents/skills/minigo-perf/SKILL.md)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业，[持续 fuzz](.github/workflows/fuzz.yml)独立运行。
main 推送按[发布计划](.github/scripts/release-plan.mjs)判断是否发布 Rust 和 npm 快照。

本地验包需要完整 Git 历史和干净工作树。运行 `make release-package release-verify`，产物默认写入 `build/release/`。
临时验证本地修改时可加 `RELEASE_FLAGS=--allow-dirty`。自定义 `RELEASE_OUTPUT` 请使用专用目录。
