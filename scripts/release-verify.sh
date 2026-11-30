#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
output="$repository/build/release"
while (($#)); do
	case "$1" in
	--output)
		if (($# < 2)); then
			echo "usage: release-verify.sh [--output PATH]" >&2
			exit 2
		fi
		output=$(realpath -m "$2")
		shift 2
		;;
	*)
		echo "usage: release-verify.sh [--output PATH]" >&2
		exit 2
		;;
	esac
done

manifest="$output/release.json"
test -f "$manifest"
version=$(node -e 'const value=require(process.argv[1]);process.stdout.write(value.version)' "$manifest")
expected_npm_integrity=$(node -e 'const value=require(process.argv[1]);process.stdout.write(value.npmIntegrity)' "$manifest")
runtime_crate="$output/mini-go-$version.crate"
npm_tarball="$output/d7z-team-mini-go-$version.tgz"
source_root="$output/source"
# Build consumers from the archived source without probing an ancestor repository.
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-buildvcs=false"
for file in "$runtime_crate" "$npm_tarball"; do test -f "$file"; done
(cd "$output" && sha256sum --check SHA256SUMS)
actual_npm_integrity=$(node -e 'const {createHash}=require("node:crypto");const {readFileSync}=require("node:fs");process.stdout.write(`sha512-${createHash("sha512").update(readFileSync(process.argv[1])).digest("base64")}`)' "$npm_tarball")
if [[ "$actual_npm_integrity" != "$expected_npm_integrity" ]]; then
	echo "npm tarball integrity does not match the release manifest" >&2
	exit 1
fi

if grep -Eq '^[^/]+/(tests|target|cmd)/|/go\.mod$|/\.gitignore$' "$output/mini-go.files"; then
	echo "mini-go crate contains repository-only files" >&2
	exit 1
fi
if ! grep -q '/LICENSE-Go$' "$output/mini-go.files"; then
	echo "mini-go crate is missing the Go license" >&2
	exit 1
fi
if grep -Eq '/(tests|target|node_modules|src)/' "$output/npm.files"; then
	echo "npm tarball contains development files" >&2
	exit 1
fi
if ! grep -q '^package/LICENSE-Go$' "$output/npm.files"; then
	echo "npm tarball is missing the Go license" >&2
	exit 1
fi

temporary=$(mktemp -d "${TMPDIR:-/tmp}/mini-go-release-verify.XXXXXX")
trap 'rm -rf "$temporary"' EXIT
export NPM_CONFIG_CACHE=${NPM_CONFIG_CACHE:-"$temporary/npm-cache"}
tar -xf "$runtime_crate" -C "$temporary"
mkdir "$temporary/npm"
tar -xf "$npm_tarball" -C "$temporary/npm"
node -e 'const value=require(process.argv[1]);if(value.version!==process.argv[2])process.exit(1)' \
	"$temporary/npm/package/package.json" "$version"
runtime="$temporary/mini-go-$version"
consumer="$temporary/consumer"
mkdir "$consumer"
cat >"$consumer/Cargo.toml" <<EOF
[package]
name = "mini-go-release-consumer"
version = "0.0.0"
edition = "2024"

[dependencies]
mini-go = { path = "$runtime", features = ["rpc-gateway", "stdlib-host", "dap-stdio"] }
EOF
mkdir "$consumer/src"
cat >"$consumer/src/main.rs" <<'EOF'
use mini_go::{ffi::Cancellation, InstanceOptions, LoadOptions, Program};
use std::sync::Arc;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let image = std::fs::read(std::env::args().nth(1).ok_or("missing image path")?)?;
    let program = Arc::new(Program::load(&image, LoadOptions::default())?);
    let instance = program.instantiate(InstanceOptions::default())?;
    let cancel = Cancellation::default();
    let result = instance.start("default", &[])?.wait(&cancel);
    instance.shutdown(&cancel)?;
    assert_eq!(result?.roots[0].integer()?, 42);
    Ok(())
}
EOF
consumer_target=${CARGO_TARGET_DIR:-"$output/cargo-target"}
CARGO_TARGET_DIR="$consumer_target" cargo generate-lockfile --manifest-path "$consumer/Cargo.toml"
CARGO_TARGET_DIR="$consumer_target" cargo run --release --manifest-path "$consumer/Cargo.toml" --locked -- "$source_root/testdata/debug/image.json"

make -C "$source_root" _rpc-go-peer
MINIGO_PACKAGE_TARBALL="$npm_tarball" \
	MINIGO_RPC_GO_PEER="$source_root/bin/mini-go-rpc-peer-go" \
	npm --prefix "$source_root/playground/runtime-typescript" run test:package
npm publish "$npm_tarball" --dry-run --tag git --access public >/dev/null

echo "Verified Mini-Go $version release artifacts"
