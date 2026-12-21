#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

rust_core=playground/runtime-rust/src
rust_sources=$(find "$rust_core" -type f -name '*.rs' -print | sort)
core_paths=()
while IFS= read -r path; do
	case "$path" in
	'' | */dap.rs | */rpc/* | */server.rs | */server/* | */stdlib_host/* | */transport.rs | */transport/* | */lib.rs) continue ;;
	esac
	core_paths+=("$path")
done <<<"$rust_sources"
if ((${#core_paths[@]} == 0)); then
	printf 'no Rust VM core sources found in %s\n' "$rust_core" >&2
	exit 1
fi
status=0
rg -n '(crate|super)::(rpc|stdlib_host|dap|server|transport)\b|\b(tokio|futures_util|tokio_rustls|tokio_tungstenite)::' "${core_paths[@]}" || status=$?
if ((status == 0)); then
	printf 'the Rust VM core imports debug, RPC or asynchronous transport code\n' >&2
	exit 1
elif ((status != 1)); then
	printf 'Rust VM boundary scan failed (rg exit %d)\n' "$status" >&2
	exit "$status"
fi

internal=$(find compiler runtime stdlib ffi rpc tooling cmd integrations -type d -name internal -print -quit)
if [[ -d internal || -n "$internal" ]]; then
	printf 'source tree contains an internal directory: %s\n' "${internal:-internal}" >&2
	exit 1
fi

if ! package_data=$(go list -f '{{.ImportPath}}|{{.Name}}|{{join .Imports " "}}' \
	. ./compiler/... ./runtime/... ./stdlib/... ./ffi/... ./rpc/... ./tooling/... ./cmd/...); then
	printf 'go list failed; dependency boundary checks were not completed\n' >&2
	exit 1
fi

awk -F '[|]' -v module='github.com/d7z-team/mini-go' '
BEGIN { module_prefix = module "/" }
function has_import(name, subpackages,    expected, i, count, imports) {
	expected = module_prefix name
	count = split($3, imports, " ")
	for (i = 1; i <= count; i++) {
		if (imports[i] == expected || (subpackages && index(imports[i], expected "/") == 1)) {
			return 1
		}
	}
	return 0
}
function is_package(name, subpackages,    expected) {
	expected = module_prefix name
	return $1 == expected || (subpackages && index($1, expected "/") == 1)
}
function violation(message) {
	print message ": " $1 > "/dev/stderr"
	failed = 1
}
{
	if ($1 == module &&
		(has_import("rpc", 1) || has_import("stdlib/host", 1) || has_import("tooling", 1) || has_import("cmd", 1))) {
		violation("the root facade imports an RPC, host, tooling, or command implementation")
	}
	if (is_package("ffi", 1) &&
		(has_import("compiler", 1) || has_import("runtime", 1) || has_import("rpc", 1) ||
		 has_import("stdlib", 1) || has_import("tooling", 1) || has_import("cmd", 1))) {
		violation("FFI imports a project implementation package")
	}
	if (is_package("runtime", 1) && has_import("compiler", 0)) {
		violation("runtime imports the compiler facade")
	}
	if (is_package("compiler", 1) && has_import("runtime", 0)) {
		violation("compiler imports the runtime implementation")
	}
	if (is_package("compiler", 1) && has_import("tooling", 1)) {
		violation("compiler imports tooling")
	}
	if ((is_package("compiler", 1) || is_package("runtime", 1)) &&
		(has_import("rpc", 1) || has_import("tooling/mrpc", 1))) {
		violation("compiler or runtime imports RPC or MRPC tooling")
	}
	if ($1 == module_prefix "rpc" &&
		(has_import("compiler", 1) || has_import("runtime", 1) ||
		 has_import("stdlib", 1) || has_import("tooling", 1))) {
		violation("the RPC package imports compiler, VM, stdlib, or tooling packages")
	}
	if ($1 == module_prefix "stdlib" &&
		(has_import("compiler", 1) || has_import("runtime", 1) ||
		 has_import("rpc", 1) || has_import("tooling", 1))) {
		violation("the standard-library source package imports project implementation packages")
	}
	if (is_package("stdlib/host", 1) &&
		(has_import("compiler", 1) || has_import("runtime", 1) ||
		 has_import("tooling", 1) || has_import("cmd", 1))) {
		violation("a standard-library host package imports compiler, runtime, tooling, or command packages")
	}
	if (!is_package("cmd", 1) && $2 == "main") {
		violation("a library-owned directory contains an executable package")
	}
	if (is_package("cmd", 1) && $2 != "main") {
		violation("the command tree contains a non-executable package")
	}
}
END {
	exit failed
}
' <<<"$package_data"
