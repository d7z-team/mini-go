# 开发指南

## 环境准备

完整检查需要 Git、GNU Make、Bash 4+、ripgrep、`sha256sum`、[Go](.go-version)、[Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](.node-version) 和 npm。在仓库根目录准备依赖和测试镜像。

```bash
make deps
bash scripts/language-oracle.sh --prepare
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
```

## 日常工作流

先测改动包和调用方。并发或资源回收改动用 `make race TEST_PACKAGES='./runtime/...'`，包路径按需替换。文档和[技能](.agents/skills/)用 `make check-docs`，示例按文中命令试跑。

提交前执行 `make fmt fmt-rust fmt-typescript`，按下表更新派生物，再执行 `make check`。分项命令见 [Makefile](Makefile) 或 `make help`。

## 生成与派生物

1.0.0 前各格式、契约和缓存统一用 v1，变更通过[编译器标识](cmd/mini-go-dev/compiler_identity.go)和内容摘要区分。

| 场景 | 命令 |
| --- | --- |
| 按[清单](testdata/runtime/manifest.json)准备本地测试镜像 | `make artifacts` |
| [生成输入](generate.go)或编译器标识变更 | `make generate` |
| 标准库上游源码或 API 基线变更 | [同步上游](.agents/skills/minigo-stdlib/SKILL.md#同步上游) |
| 标准库公开声明或注释变更 | `make doc` |

## CI 与发布

[CI](.github/workflows/publish.yml) 按变更范围选择作业。推送 main 后由[发布计划](.github/scripts/release-plan.mjs)决定是否发布快照。

本地验包需要完整 Git 历史。运行 `make release-package release-verify`，包含未提交改动时加 `RELEASE_FLAGS=--allow-dirty`。产物默认写入 `build/release/`。
