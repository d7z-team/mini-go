# 开发指南

## 环境准备

需要 Git、GNU Make、Bash 4+、ripgrep、`sha256sum` 和 [Go](.go-version)。
完整检查还需 [Rust](playground/runtime-rust/Cargo.toml)（rustfmt、Clippy）、[Node.js](.node-version) 和 npm。
首次在仓库根目录安装依赖并准备[语言差分](testdata/syntax/oracle/README.md)工具链和测试镜像。

```bash
make deps
bash scripts/language-oracle.sh --prepare
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
```

## 日常工作流

先测改动包和调用方。并发或资源回收改动加跑 `make race TEST_PACKAGES='./rpc/...'`，包路径按需替换。
文档和[技能](.agents/skills/)用 `make check-docs`，修改过的示例另行试跑。

提交前运行 `make fmt fmt-rust fmt-typescript`，按需[更新派生物](#生成与派生物)，再用 `make check` 完整验证。
分项命令见 [Makefile](Makefile) 或 `make help`，失败重放与 fuzz 见[验证流程](.agents/skills/minigo-verify/SKILL.md)。

## 生成与派生物

发布 1.0.0 前，项目格式、执行契约、调试符号与缓存版本统一为 v1。变更通过编译器标识与内容摘要区分。

- 缺少本地测试镜像时，用 `make artifacts` 按[已提交的清单](testdata/runtime/manifest.json)补齐。
- [生成输入](generate.go)或[编译器标识](cmd/mini-go-dev/compiler_identity.go)变化时，用 `make generate` 更新绑定、契约、镜像与清单。标识覆盖 Go 模块文件、`compiler/` 和 `runtime/bytecode/` 的非测试源码。
- 标准库公开声明或注释变化时，用 `make doc` 更新[参考文档](docs/reference/README.md)。上游源码与 API 快照见[标准库同步](.agents/skills/minigo-stdlib/SKILL.md#同步上游)。

## CI 与发布

[CI](.github/workflows/publish.yml)按[变更范围](.github/workflows/changes.yml)选择作业。推送 main 后由[发布计划](.github/scripts/release-plan.mjs)决定是否发布 Rust 和 npm 快照。

本地验包需要完整 Git 历史。运行 `make release-package release-verify`，验证未提交修改时加 `RELEASE_FLAGS=--allow-dirty`。默认输出到 `build/release/`，自定义 `RELEASE_OUTPUT` 时使用专用目录。
