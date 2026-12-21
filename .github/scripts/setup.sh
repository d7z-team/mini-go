#!/usr/bin/env bash
set -euo pipefail

job=${1:?expected a CI job}
case "$job" in
	go) components=(--component rustfmt) ;;
	rust) components=(--component rustfmt --component clippy) ;;
	publish) components=() ;;
	typescript) ;;
	*) printf 'Unknown job: %s\n' "$job" >&2; exit 2 ;;
esac

go version
go mod download
if [[ $job != typescript ]]; then
	rustup toolchain install "$RUSTUP_TOOLCHAIN" --no-self-update --profile minimal "${components[@]}"
	rustc --version
fi

case "$job" in
	go)
		if ! command -v rg >/dev/null; then
			sudo apt-get update
			sudo apt-get install -y ripgrep
		fi
		rg --version
		rustfmt --version
		GOBIN="$RUNNER_TEMP/ci-bin" make install-lint
		"$RUNNER_TEMP/ci-bin/golangci-lint" version
		echo "$RUNNER_TEMP/ci-bin" >> "$GITHUB_PATH"
		bash scripts/language-oracle.sh --prepare
		;;
	rust)
		cargo fetch --locked --manifest-path playground/runtime-rust/Cargo.toml
		cargo clippy --version
		;;
	typescript)
		make deps
		npm exec --prefix playground/runtime-typescript -- playwright install --with-deps chromium firefox
		;;
	publish)
		# Use the cache restored by setup-node throughout packaging and verification.
		cache=$(npm config get cache)
		echo "NPM_CONFIG_CACHE=$cache" >> "$GITHUB_ENV"
		go_cache=$(go env GOCACHE)
		echo "GOCACHE=$go_cache" >> "$GITHUB_ENV"
		# The SDK itself is installed once, in the staged release tree.
		version=$(node -p 'require("./playground/runtime-typescript/package-lock.json").packages["node_modules/playwright"].version')
		prefix="$RUNNER_TEMP/publishing-tools"
		npm install --global --prefix "$prefix" npm@12.0.2 "playwright@$version"
		export PATH="$prefix/bin:$PATH"
		echo "$prefix/bin" >> "$GITHUB_PATH"
		npm --version
		playwright --version
		playwright install --with-deps chromium
		;;
esac
