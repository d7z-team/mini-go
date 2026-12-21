# 开发指南

以下命令在仓库根执行。用 `make help` 查看入口，组件分工见[架构](ARCHITECTURE.md)，宿主与命令行接入见[使用指南](USAGE.md)。

## 开发环境

准备 Git、GNU Make、Bash 4+、ripgrep 和 `sha256sum`。工具链按用途选择。

| 用途 | 来源 |
| --- | --- |
| Go 构建 | [go.mod](go.mod) 声明最低版本。[Makefile](Makefile) 与 CI 共用 [.go-version](.go-version)，本地可设置 `GOTOOLCHAIN` |
| 语言差分 | [对照脚本](scripts/language-oracle.sh)选择本地用例工具链，[发行版语料](testdata/syntax/oracle/README.md#go-发行版语料)沿用来源版本 |
| 标准库参考 | [包策略与参考版本](cmd/mini-go-dev/core_api.go)，同步方式见[标准库同步](#标准库同步) |
| Rust | 最低版本见 [Cargo.toml](playground/runtime-rust/Cargo.toml)，安装 Cargo、rustfmt 与 Clippy |
| SDK、扩展和脚本 | CI 使用 [.node-version](.node-version) 指定的 Node.js 主版本，最低版本见 [SDK 配置](playground/runtime-typescript/package.json) 的 engines |

首次完整验证时，按锁文件安装 SDK 和扩展依赖，准备浏览器和本地测试镜像。单独安装可用 `make deps-typescript` 或 `make deps-vscode`。

```bash
make deps
npm exec --prefix playground/runtime-typescript -- playwright install chromium firefox
make artifacts
make check
```

## 日常工作流

先跑目标测试，再按影响范围合并下表所列检查。生成完成后再启动消费端。
例如 `make test TEST_PACKAGES='./integrations' TEST_FLAGS='-run TestRPC -count=1'`。自定义 `TEST_FLAGS` 会替换默认参数。

| 变更 | 验证 |
| --- | --- |
| 手写文档或仓库技能 | `make check-docs`，核对命令和改动示例。技能另查客户端发现和典型任务选择 |
| CLI 或根示例 | `make test-examples` 逐文件运行 [examples](examples/) |
| Go 实现 | 所属包测试与 `make lint test build` |
| 并发、取消或资源生命周期 | 验证失败清理，Go 加跑对应包 race，如 `make race TEST_PACKAGES='./rpc/...'` |
| 语言语义 | 用 `make test-language-oracle ORACLE=valid/control_headers.mgo` 定位，再跑 `make test-language-oracle` |
| 编译器、标准库、字节码、schema 或生成器 | `make generate` 后核对派生差异和所有消费端。标准库公开声明或注释变化时另跑 `make doc` |
| Rust 原生实现 | 目标 Cargo 测试使用 `test-release` profile，再跑 `make lint-rust test-rust`，核对[各 feature](playground/runtime-rust/README.md#功能开关) |
| TypeScript SDK 或 VM | `make test-typescript` 覆盖 strict、Vite 构建、静态检查、Node、浏览器、Worker 和安装包 |
| 跨语言 RPC | 绑定与 wire 测试，`make test-interop` 验证 Go/Rust 和 Go provider。涉及 SDK 时另跑 `make test-typescript` |
| VS Code 扩展 | `make test-vscode` 测试并打包到 `/tmp/mini-go.vsix` |
| 构建、CI 或发布脚本 | `make test-scripts`，涉及实际包内容时补[本地验包](#ci-与发布) |

`make check` 串行编排上表的常规检查。生成、race、持续 fuzz、coverage 和发布验包单独运行。
`make fmt` 格式化 Go 与手写的 Mini-Go 源码和宿主契约。Rust 使用 `cargo fmt --all --manifest-path playground/runtime-rust/Cargo.toml`，
SDK 使用 `npm --prefix playground/runtime-typescript run format`。语言差分用例保留原始输入。

## 生成与派生物

- 仅缺本地镜像时，用 `make runtime-execution-image` 准备多端执行输入，`make runtime-stdlib-image` 准备 Rust 标准库输入，
  或用 `make artifacts` 同时准备并按已提交的 manifest 校验。
- 生成输入变化时用 `make generate` 按 [generate.go](generate.go) 的顺序更新绑定、编解码、规范、身份、镜像与清单。
  编译身份覆盖模块文件与 compiler、runtime/bytecode 中的非测试源码，排除自身输出。标准库内容通过包摘要参与镜像身份。
- 从源模型修改 schema、envelope 或缓存格式，同步版本域、[字节码规范](spec/bytecode.json)、独立调试符号与[共享测试数据](testdata/README.md)。
  审阅跟踪文件差异与新文件，重复生成应保持一致。
- `make doc` 从源码注释生成[标准库参考](docs/reference/README.md)。`make lint` 校验生成页、依赖边界、标准库摘要、API 快照和源码格式。

## 标准库同步

普通构建读取 [stdlib/src](stdlib/src/)。先检查[上游选择与补丁](stdlib/upstream/)和[输出清单](stdlib/upstream/files.sha256)。
[同步器](cmd/mini-go-dev/stdlib_sync.go)校验 Go 源码摘要，在临时目录适配构建条件与导入路径，应用补丁并同步 [Go 许可证](stdlib/LICENSE_GO)。
同包本地实现独立维护，如[浮点位转换](stdlib/src/math/floatbits.mgo)。本地冲突先整理到补丁或同包文件。

更新上游选择或补丁时，用匹配参考版本的工具链同步。仅在参考版本或包范围变化时重建 API 快照，使用 JSON v1。

```bash
GOTOOLCHAIN=go1.27.5 go run ./cmd/mini-go-dev stdlib-sync
GOTOOLCHAIN=go1.27.5 GOEXPERIMENT=nojsonv2 go run ./cmd/mini-go-dev core-api snapshot
```

用 `go run ./cmd/mini-go-dev core-api verify -json` 查看差异。审阅源码、许可、快照和生成结果，运行 `make fmt generate doc check`。

## 测试组织

- 单包行为、benchmark 和 fuzz 留在所属包，根目录只测嵌入入口。同一领域的复杂构造器集中到 `*_test_helpers_test.go`。
- [integrations](integrations/) 验证跨组件行为。专用源码放在 [integrations/testdata](integrations/testdata/)，共用构造器放在 [test_helpers_test.go](integrations/test_helpers_test.go)。
- 多端共用[输入和预期](testdata/README.md)，各自独立断言。官方 Go 对照使用[原始语料](testdata/syntax/oracle/README.md)，包括跨包项目。
- 上游原样算法沿用 Go 的验证。标准库本地适配和扩展用同目录 `*_test.mgo`，宿主与跨层行为用 Go 测试。
- 测试可观察结果、诊断、协议数据、缓存和资源终态。构造真实无效输入，数量断言需有明确契约。VM 状态机优先使用最小 Program 与精确 `PollSteps`。
- 跨语言命令由 Makefile 编排。Go 测试仅为 CLI、编译生成代码或跨进程行为启动子进程。测试负责回收实例、连接和 goroutine。

### Race 与 fuzz

`make fuzz-list` 列出目标，可用 `FUZZ_PACKAGES` 与 `FUZZ_PATTERN` 筛选。全包和 runtime 的变异测试先准备执行镜像。
例如 `make fuzz FUZZ_PACKAGES='./compiler/...' FUZZ_PATTERN='Parse' FUZZTIME=10s FUZZ_PARALLEL=1`，时限按目标计算。
[定时和手动任务](.github/workflows/fuzz.yml)将筛选后的目标按包名与函数名排序，交替分成两组，每个目标运行 3 分钟。
用 `make fuzz-list FUZZ_SHARD=1/2` 查看第一组，`make fuzz FUZZ_SHARD=2/2 FUZZTIME=3m` 复现第二组。默认运行全部匹配目标。
默认 `make race` 分别运行常规测试和 fuzz 种子。自定义包或 `RACE_FLAGS` 时按所选参数运行一次。
保留失败种子与原始日志，核对成功不变量和失败后的状态。语法终止性使用编译器的确定性限额，保留 panic。

## 缓存与性能

日常验证复用[编译缓存](USAGE.md#编译缓存)。缓存契约、故障注入和冷启动实验使用隔离后端或独立 `MINIGO_CACHE`。
用 `MINIGO_DEBUG=cachetrace=1` 追踪命中，`MINIGO_DEBUG=cachehash=1,cacheverify=1` 核对身份与内容。
`make clean` 清理构建与覆盖率产物，`make cache-clean` 显式清理 Mini-Go 缓存。

用 Go benchmark 与 pprof、`make bench-rust` 或 `make bench-typescript` 测量。固定工作负载、构建参数、镜像身份和并行度，
串行采样并保存原始结果。消融一次改变一个机制。将逻辑步数、dispatch、[受管存储费用](runtime/bytecode/storage_cost.go)与宿主堆、RSS 分开报告。
性能采样和严格期限测试避开重型构建，正确性独立验收。

## CI 与发布

[变更检查](.github/workflows/changes.yml)先验证文档，再按 PR 合并基线或同一工作流的成功记录选择作业。
[CI](.github/workflows/publish.yml) 按作业[准备工具与依赖](.github/scripts/setup.sh)，并行验证 Go、Rust 和 TypeScript。
Go 作业预装 `make install-lint` 指定的工具和 `bash scripts/language-oracle.sh --prepare` 选出的对照版本，生成后检查工作树。
`make coverage` 生成 `coverage.txt`、`coverage.html` 和 `build/coverage-functions.txt`。

main 推送按[两侧已发布快照](.github/scripts/release-plan.mjs)判断是否需要发布。Rust 与 npm 使用[同一快照版本](scripts/release-version.mjs)，npm 使用 `git` 标签。
[发布作业](.github/scripts/publish.mjs)在打包前和验包后核对 main，上传前核对两个注册表。已存在且摘要相同的包可复用，查询失败或摘要冲突会中止发布。
部分发布后可重新运行工作流补齐缺失的包。

本地验包需要完整 Git 历史和干净工作树。运行 `make release-package release-verify`，用独立 Rust、Node 和 Chromium 消费者验证产物。
默认输出到 `build/release/`。自定义 `RELEASE_OUTPUT` 应为仓库外或忽略的构建目录下的专用空目录、新路径或上次发布目录。
调试本地修改时可加 `RELEASE_FLAGS=--allow-dirty`。组件文档的跨目录引用以源码树为基准。
