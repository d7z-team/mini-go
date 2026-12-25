# 开发指南

## 环境准备

完整检查需要 [Go](.go-version)、[Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](playground/runtime-typescript/package.json) 和 npm，以及 Git、GNU Make、Bash 4+、ripgrep 和 `sha256sum`。在仓库根目录运行以下命令。

```bash
make deps
bash scripts/language-oracle.sh --prepare
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
```

## 日常工作流

先测改动包和调用方。并发与回收改动用 `make race TEST_PACKAGES='./runtime/...'`，按需替换包路径。文档和[技能](.agents/skills/)用 `make check-docs`，示例按文中命令试跑。

提交前运行 `make fmt fmt-rust fmt-typescript`，按需更新派生物，再运行 `make check`。分项命令见 `make help`。

## 生成与派生物

1.0.0 前各格式、契约和缓存统一用 v1。变更通过[编译器标识](cmd/mini-go-dev/compiler_identity.go)和内容摘要区分。

- `make artifacts` 按已有[清单](testdata/runtime/manifest.json)准备本地镜像。
- `make generate` 在[生成输入](generate.go)、编译器标识或共享镜像用例变更后更新绑定、镜像和清单。
- `make doc` 在标准库公开声明或注释变更后更新 API 文档。

标准库同步使用 [`goVersion`](cmd/mini-go-dev/core_api.go) 指定的 `GOTOOLCHAIN`，验证时切回[仓库 Go 版本](.go-version)。

- 上游来源或[补丁](stdlib/upstream/mini-go.patch)变更时运行 `go run ./cmd/mini-go-dev stdlib-sync`。
- 更新 API 基线时运行 `GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`。

## CI 与发布

[CI](.github/workflows/changes.yml) 先检查文档。纯文档变更涉及标准库参考页时，额外运行 `make check-reference`。代码变更触发[跨端验证](.github/workflows/publish.yml)。main 分支的快照发布由[发布计划](.github/scripts/release-plan.mjs)决定。

本地验包需要完整 Git 历史。运行 `make release-package release-verify`，包含未提交改动时加 `RELEASE_FLAGS=--allow-dirty`。产物默认写入 `build/release/`。
