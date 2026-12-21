#!/usr/bin/env bash
set -euo pipefail

list=false
if [[ ${1:-} == --list ]]; then
	list=true
	shift
fi
if (($# == 0)); then set -- ./...; fi

shard=${FUZZ_SHARD-1/1}
if [[ ! $shard =~ ^([1-9][0-9]{0,8})/([1-9][0-9]{0,8})$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
	echo "FUZZ_SHARD must be index/count with 1 <= index <= count" >&2
	exit 2
fi
index=${BASH_REMATCH[1]}
count=${BASH_REMATCH[2]}

packages=$(go list "$@")
targets=()
while IFS= read -r package; do
	[[ -n $package ]] || continue
	listed=$(go test "$package" -run '^$' -list "${FUZZ_PATTERN:-^Fuzz}")
	while IFS= read -r name; do
		if [[ $name == Fuzz* && $name != *[[:space:]]* ]]; then
			targets+=("$package $name")
		fi
	done <<<"$listed"
done <<<"$packages"

if ((${#targets[@]} == 0)); then
	echo "No fuzz targets match the selected packages and FUZZ_PATTERN" >&2
	exit 1
fi
# Every worker derives the same ordering, independent of go list and locale.
ordered=$(printf '%s\n' "${targets[@]}" | LC_ALL=C sort)
mapfile -t targets <<<"$ordered"
if ((index > ${#targets[@]})); then
	echo "No fuzz targets in shard $shard" >&2
	exit 1
fi
for ((i = index - 1; i < ${#targets[@]}; i += count)); do
	target=${targets[i]}
	read -r package name <<<"$target"
	printf '%s %s\n' "$package" "$name"
	if [[ $list == false ]]; then
		go test "$package" -run '^$' -fuzz "^${name}$" \
			-fuzztime="${FUZZTIME:-10s}" -parallel="${FUZZ_PARALLEL:-1}"
	fi
done
