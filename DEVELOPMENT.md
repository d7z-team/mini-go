# 开发指南

## 环境准备

在仓库根使用 Git、GNU Make、Bash 4+、ripgrep、`sha256sum` 和 [Go](.go-version)。
完整检查还需 [Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](.node-version) 和 npm。
[语言差分](testdata/syntax/oracle/README.md)按语料选择 Go 工具链。CI 的安装步骤见[准备脚本](.github/scripts/setup.sh)。

```bash
make deps
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
make check
```

## 日常工作流

用 `make help` 查看[目标](Makefile)。先测改动所在的包，再验证受影响的调用方。

- 修改文档或[技能](.agents/skills/)后运行 `make check-docs`，另行试跑示例。
- 修改编辑器功能时，Go 服务用 `go test ./tooling/lsp ./tooling/dap ./cmd/mini-go`，扩展与 VSIX 用 `make test-vscode`。
- 并发和资源回收改动按包加跑 `make race TEST_PACKAGES='./rpc/...'`。fuzz 和失败重放见[验证流程](.agents/skills/minigo-verify/SKILL.md)。

三端格式化用 `make fmt fmt-rust fmt-typescript`。按需[更新派生物](#生成与派生物)后，用 `make check` 完整验证。

## 生成与派生物

- 本地缺少镜像时，用 `make artifacts` 按[已提交的清单](testdata/runtime/manifest.json)准备测试镜像。
- 修改[生成输入](generate.go)后运行 `make fmt generate`。Go 模块文件、`compiler/` 和 `runtime/bytecode/` 的非测试源码会影响[编译器标识](cmd/mini-go-dev/compiler_identity.go)和镜像。
- 标准库公开声明或注释变化后，用 `make doc` 更新[参考文档](docs/reference/README.md)。上游源码与 API 快照见[标准库同步](.agents/skills/minigo-stdlib/SKILL.md#同步上游)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业，[持续 fuzz](.github/workflows/fuzz.yml)独立运行。推送 main 后由[发布计划](.github/scripts/release-plan.mjs)决定是否发布 Rust 和 npm 快照。

本地验包需要完整 Git 历史。运行 `make release-package release-verify`，验证未提交修改时加 `RELEASE_FLAGS=--allow-dirty`。默认输出到 `build/release/`，自定义 `RELEASE_OUTPUT` 时使用专用目录。
