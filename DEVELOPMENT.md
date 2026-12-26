# 开发指南

## 环境准备

需要 [Go](.go-version)、[Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](playground/runtime-typescript/package.json) 和 npm，以及 Git、GNU Make、Bash 4+、ripgrep 和 `sha256sum`。在仓库根目录执行以下命令，浏览器系统依赖见 [CI 环境脚本](.github/scripts/setup.sh)。

```bash
make deps
bash scripts/language-oracle.sh --prepare
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
```

## 日常工作流

先测改动包及调用方。文档和[技能](.agents/skills/)用 `make check-docs`，示例按文中命令试跑。涉及并发或资源回收时，另对相关包运行 `make race`。

提交前运行 `make fmt fmt-rust fmt-typescript`，按下表更新派生物，再运行 `make check`。分项命令见 `make help`。

## 生成与派生物

1.0.0 前各格式、契约和缓存统一用 v1，变更通过[编译器标识](cmd/mini-go-dev/compiler_identity.go)和内容摘要区分。

| 场景 | 命令 |
| --- | --- |
| 按已有[清单](testdata/runtime/manifest.json)准备本地镜像 | `make artifacts` |
| 编译器标识、[生成输入](generate.go)或[共享镜像用例](testdata/README.md)变化 | `make generate` |
| 标准库公开声明或注释变化 | `make doc`，用 `make check-reference` 校验 |
| 直接试跑本地 CLI 或 TypeScript SDK | 生成后用 `make build` 或 `make build-typescript` 重建对应产物 |

标准库同步使用 [`goVersion`](cmd/mini-go-dev/core_api.go) 指定的 `GOTOOLCHAIN`，验证时切回仓库 Go 版本。

- 上游源码或[补丁](stdlib/upstream/mini-go.patch)变化后运行 `go run ./cmd/mini-go-dev stdlib-sync`。
- 更新 API 基线用 `GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot`。

## CI 与发布

[主工作流](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择检查，main 分支按[发布计划](.github/scripts/release-plan.mjs)生成快照。竞态和模糊测试由[独立工作流](.github/workflows/fuzz.yml)运行。

本地验包需要完整 Git 历史。运行 `make release-package release-verify`，包含未提交改动时加 `RELEASE_FLAGS=--allow-dirty`。产物默认写入 `build/release/`。
