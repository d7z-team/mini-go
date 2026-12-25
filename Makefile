.DEFAULT_GOAL := help
# 避免共享产物构建与严格期限测试相互争用；语言工具内部仍可并行。
.NOTPARALLEL:

export GOTOOLCHAIN ?= go$(shell cat .go-version)

TEST_PACKAGES ?= ./...
TEST_FLAGS ?= -timeout=20m
RACE_FLAGS ?= -timeout=10m -p=1
COVERAGE_PROFILE ?= coverage.txt
COVERAGE_HTML ?= coverage.html
FUZZ_PACKAGES ?= ./...
export FUZZ_PATTERN ?= ^Fuzz
export FUZZTIME ?= 10s
export FUZZ_PARALLEL ?= 1
RUST_TEST_FLAGS ?=
TYPESCRIPT_PACK_OUTPUT ?= $(CURDIR)/build/npm
RELEASE_OUTPUT ?= $(CURDIR)/build/release
RELEASE_FLAGS ?=

golangci_package := github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.13.2
golangci_lint := go run $(golangci_package)
minigo := go run ./cmd/mini-go
minigo_dev := go run ./cmd/mini-go-dev
rust_dir := playground/runtime-rust
upstream_sources = $(addprefix stdlib/src/,$(shell awk '{print $2}' stdlib/upstream/files.sha256))
minigo_dirs := cmd/mini-go/testdata examples integrations/testdata $(rust_dir)/examples \
	rpc/gateway stdlib/host stdlib/src stdlib/testdata testdata/asm/source testdata/debug/source \
	testdata/rpc/schema testdata/rpc/source testdata/runtime/source testdata/stdlib-host/source
# 诊断和构建标签测试需要保留语法错误。
invalid_sources := integrations/testdata/compiler/diagnostic/bad.mgo integrations/testdata/compiler/tags/fallback.mgo
minigo_sources = $(filter-out $(upstream_sources) $(invalid_sources) %_mrpc_gen.mgo,\
	$(shell find $(minigo_dirs) -type f \( -name '*.mgo' -o -name '*.mrpc' \) -print | sort))
cargo_flags := --locked --manifest-path $(rust_dir)/Cargo.toml
rust_test_profile := test-release
typescript_dir := playground/runtime-typescript
npm := npm --prefix $(typescript_dir)
go_test_inputs := $(if $(filter ./...,$(TEST_PACKAGES)),_check-execution-image,_check-identity)
go_fuzz_inputs := $(if $(filter ./... ./runtime ./runtime/...,$(FUZZ_PACKAGES)),_check-execution-image,_check-identity)
check_image := $(minigo_dev) runtime-manifest -check-image
.PHONY: help check generate doc artifacts runtime-images runtime-execution-image runtime-stdlib-image _check-identity _check-runtime-images _check-execution-image _check-stdlib-image
help: ## 显示常用目标与说明
	@awk 'BEGIN { print "用法：make <目标> [变量=值]\n" } /^[a-zA-Z][a-zA-Z0-9_-]*:.*## / { split($$0, parts, ":"); sub(/^.*## /, ""); printf "  %-24s %s\n", parts[1], $$0 }' $(MAKEFILE_LIST)

check: check-docs _check-runtime-images lint test build test-examples test-language-oracle lint-rust test-rust test-interop test-typescript test-vscode test-scripts ## 完整验证；先准备工具、deps 和生成产物

.PHONY: check-docs check-reference test-examples test-language-oracle
check-docs: ## 检查本地文档链接、标题锚点和仓库技能
	@node scripts/check-docs.mjs

check-reference: ## 校验标准库生成文档
	@$(minigo) doc -out docs/reference -check std

test-examples: build ## 逐文件运行 examples 下的独立程序
	@bash -eO globstar -c 'for source in examples/**/*.mgo; do \
		echo "$$source"; \
		./bin/mini-go run "$$source"; \
	done'

test-language-oracle: build ## 对照 Go 源码行为、优化级别和上游语料
	@bash scripts/language-oracle.sh "$(CURDIR)/bin/mini-go" "$(ORACLE)"

# generate 更新全部事实；artifacts 按提交的 manifest 准备本地镜像。
generate: ## 更新全部绑定、契约、镜像与 manifest
	@go generate .

doc: ## 从源码注释生成 API 文档
	@$(minigo) doc -out docs/reference std

artifacts: runtime-images ## 准备本地测试镜像

runtime-images: runtime-execution-image runtime-stdlib-image ## 准备并校验 execution 与 stdlib 测试镜像

runtime-execution-image: ## 准备并校验跨 VM execution 测试镜像
runtime-execution-image: vector_generator := runtime-vectors

runtime-stdlib-image: ## 准备并校验 Rust 标准库测试镜像
runtime-stdlib-image: vector_generator := runtime-stdlib-vectors

runtime-execution-image runtime-stdlib-image: runtime-%-image: _check-identity
	@if ! $(check_image) "$*.json.gz" >/dev/null 2>&1; then \
		go generate -run '$(vector_generator) ' . && $(check_image) "$*.json.gz"; \
	fi

_check-identity:
	@$(minigo_dev) compiler-identity -out runtime/bytecode/identity.go -check

_check-runtime-images: _check-execution-image _check-stdlib-image

_check-execution-image _check-stdlib-image: _check-%-image: _check-identity
	@image="testdata/runtime/$*.json.gz"; \
		test -f "$$image" || { echo "Missing $$image; run make runtime-$*-image" >&2; exit 1; }; \
		$(check_image) "$*.json.gz" || { echo "Run make runtime-$*-image to prepare $$image" >&2; exit 1; }

# 常规 Go 任务由 Go testing 自动发现。
.PHONY: build test coverage race fmt lint install-lint fuzz fuzz-list
build: _check-identity ## 构建 Go 包与 bin/ 下的命令
	@go build ./...
	@go build -o bin/ ./cmd/...

test: $(go_test_inputs) ## Go 测试；支持 TEST_PACKAGES、TEST_FLAGS
	@go test $(TEST_FLAGS) $(TEST_PACKAGES)

coverage: $(go_test_inputs) ## Go 覆盖率；使用 TEST_PACKAGES、TEST_FLAGS
	@go test $(TEST_FLAGS) -covermode=atomic -coverprofile="$(COVERAGE_PROFILE)" $(TEST_PACKAGES)
	@go tool cover -html="$(COVERAGE_PROFILE)" -o "$(COVERAGE_HTML)"
	@mkdir -p build
	@go tool cover -func="$(COVERAGE_PROFILE)" -o build/coverage-functions.txt
	@tail -n 1 build/coverage-functions.txt

race: $(go_test_inputs) ## Go race；使用 TEST_PACKAGES、RACE_FLAGS
ifeq ($(TEST_PACKAGES):$(origin RACE_FLAGS),./...:file)
	@go test -race $(RACE_FLAGS) -skip '^Fuzz' $(TEST_PACKAGES)
	@go test -race $(RACE_FLAGS) -run '^Fuzz' $(TEST_PACKAGES)
else
	@go test -race $(RACE_FLAGS) $(TEST_PACKAGES)
endif

fmt: ## 格式化 Go、Mini-Go 与 MRPC 源码
	@$(golangci_lint) fmt --config .golangci.yml
	@$(minigo) fmt -w $(minigo_sources)

install-lint: ## 安装与本地 fmt 和 lint 相同版本的 golangci-lint
	@go install $(golangci_package)

lint: _check-identity check-reference ## Go lint、依赖边界、标准库 API、源码格式与生成文档检查
	@bash scripts/check-boundaries.sh
	@cd stdlib/src && sha256sum --quiet -c ../upstream/files.sha256
	@$(minigo_dev) core-api verify
	@$(minigo) fmt -check $(minigo_sources)
	@$(golangci_lint) run --config .golangci.yml ./...

fuzz: $(go_fuzz_inputs) ## 持续变异，支持 FUZZ_PACKAGES、FUZZ_PATTERN、FUZZTIME、FUZZ_PARALLEL、FUZZ_SHARD
	@bash scripts/fuzz.sh $(FUZZ_PACKAGES)

fuzz-list: _check-identity ## 列出所选包中匹配的 fuzz 函数
	@bash scripts/fuzz.sh --list $(FUZZ_PACKAGES)

# 原生功能测试使用完整应用 feature；外部 Go broker 单独归跨进程验证。
.PHONY: fmt-rust lint-rust test-rust bench-rust test-interop _rpc-go-peer
fmt-rust: ## 格式化 Rust 工作区
	@cargo fmt --all --manifest-path $(rust_dir)/Cargo.toml

lint-rust: _check-execution-image ## Rust 格式、最小 feature 编译与完整 Clippy
	@cargo fmt --all --manifest-path $(rust_dir)/Cargo.toml --check
	@cargo check $(cargo_flags) -p mini-go --no-default-features
	@for feature in dap dap-stdio rpc rpc-gateway stdlib-host; do cargo check $(cargo_flags) -p mini-go --no-default-features --features "$$feature" || exit; done
	@cargo clippy $(cargo_flags) --workspace --all-features --all-targets -- -D warnings

test-rust: _check-runtime-images ## 优化构建的原生 VM、DAP、RPC、Host 与标准库测试
	@cargo test $(cargo_flags) --profile $(rust_test_profile) -p mini-go --features dap-stdio,rpc-gateway,stdlib-host --no-fail-fast $(RUST_TEST_FLAGS)

bench-rust: _check-identity ## Rust 执行、分配与 GC 基准
	@cargo bench $(cargo_flags) --bench runtime

_rpc-go-peer: _check-identity
	@go build -o bin/mini-go-rpc-peer-go ./cmd/mini-go-rpc-peer-go

test-interop: _check-stdlib-image _rpc-go-peer ## Go/Rust RPC 互操作与 Go provider 标准库验证
	@go build -o bin/mini-go-dev ./cmd/mini-go-dev
	@cargo build $(cargo_flags) -p mini-go-rpc-peer-rust
	@metadata="$$(cargo metadata $(cargo_flags) --no-deps --format-version=1)" && \
		target="$$(printf '%s' "$$metadata" | node -pe 'JSON.parse(require("node:fs").readFileSync(0, "utf8")).target_directory')" && \
		MINIGO_RPC_GO_PEER="$(CURDIR)/bin/mini-go-rpc-peer-go" MINIGO_RPC_RUST_PEER="$$target/debug/mini-go-rpc-peer-rust" \
		go test ./integrations -run '^TestRPC.*Conformance$$' -count=1 -timeout=3m
	@MINIGO_HOST_BROKER="$(CURDIR)/bin/mini-go-dev" cargo test $(cargo_flags) --profile $(rust_test_profile) -p mini-go --features host-conformance --test stdlib -- --nocapture

# 依赖安装显式执行，npm build 不回调根生成流程。
.PHONY: deps deps-typescript deps-vscode build-typescript fmt-typescript lint-typescript test-typescript bench-typescript pack-typescript test-vscode
deps: deps-typescript deps-vscode ## 按锁文件安装 SDK 与扩展依赖

deps-typescript: ## 安装 TypeScript SDK 开发依赖
	@$(npm) ci

deps-vscode: ## 安装 VS Code 扩展开发依赖
	@npm --prefix vscode-ext ci

build-typescript: ## 构建 TypeScript VM、调试、RPC 和 Worker 分发
	@$(npm) run build

fmt-typescript: ## 格式化 TypeScript SDK
	@$(npm) run format

lint-typescript: build-typescript ## SDK strict 类型、生成绑定与格式检查
	@$(npm) run lint:static

test-typescript: _check-execution-image lint-typescript _rpc-go-peer ## Node、浏览器、RPC、debug 与安装包测试
	@MINIGO_RPC_GO_PEER="$(CURDIR)/bin/mini-go-rpc-peer-go" $(npm) test

bench-typescript: _check-execution-image build-typescript ## TypeScript VM 与 Worker SDK 诊断基准（不设性能门槛）
	@$(npm) run benchmark

test-vscode: ## 验证并打包 VS Code 扩展
	@npm --prefix vscode-ext test
	@npm --prefix vscode-ext run package

pack-typescript: build-typescript ## 将当前构建打包到 TYPESCRIPT_PACK_OUTPUT
	@mkdir -p "$(TYPESCRIPT_PACK_OUTPUT)"
	@cd $(typescript_dir) && npm pack --ignore-scripts --pack-destination "$(TYPESCRIPT_PACK_OUTPUT)"

.PHONY: test-scripts release-package release-verify clean cache-clean
test-scripts: ## 验证构建编排、CI 与发布脚本
	@node --test scripts/*.test.mjs .github/scripts/*.test.mjs

release-package: ## 在 RELEASE_OUTPUT 生成 crate 与 npm tarball
	@bash scripts/release-package.sh --output "$(RELEASE_OUTPUT)" $(RELEASE_FLAGS)

release-verify: ## 解包并验证 RELEASE_OUTPUT 中的分发产物
	@bash scripts/release-verify.sh --output "$(RELEASE_OUTPUT)"

clean: ## 清理 bin、build 与 Go 覆盖率产物
	@$(RM) -r bin build "$(COVERAGE_PROFILE)" "$(COVERAGE_HTML)"

cache-clean: ## 显式清理 Mini-Go 编译缓存
	@$(minigo) cache clean
