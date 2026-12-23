#!/usr/bin/env bash
set -euo pipefail

corpus=testdata/syntax/oracle
current=go1.27.5
if [[ $1 == --prepare ]]; then
    shopt -s nullglob
    for version in "$current" "$corpus"/upstream-go*/; do
        version=${version%/}
        printf '%s\n' "${version##*/upstream-}"
    done | LC_ALL=C sort -u | while read -r version; do
        GOWORK=off GOTOOLCHAIN="$version" go version
    done
    exit 0
fi
mini=$1
filter=${2:-}
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

expect_diagnostic() {
    local file=$1
    shift
    if "$@" > "$scratch/diagnostic" 2>&1 ||
        ! grep -Eq "(^|/)${file//./[.]}:[0-9]+:[0-9]+:" "$scratch/diagnostic"; then
        printf 'Expected a source diagnostic for %s from %s\n' "$file" "$*" >&2
        cat "$scratch/diagnostic" >&2
        return 1
    fi
}

# Go reads a byte-for-byte copy with its own extension. Mini-Go always
# reads the original file or project, including its real main function.
compare() {
    local source=$1 version=$current module=example
    local project="$scratch/$count" file relative level reference
    local -a input=("$source") options=()
    mkdir "$project"
    case "$source" in
        */upstream-go*/*)
            version=${source%/*}
            version=${version##*/upstream-}
            ;;
        */vm/*) module=runtime/oracle ;;
    esac
    if [[ -d "$source" ]]; then
        while IFS= read -r -d '' file; do
            relative=${file#"$source"/}
            mkdir -p "$project/$(dirname "$relative")"
            cp "$file" "$project/${relative%.mgo}.go"
        done < <(find "$source" -name '*.mgo' -print0)
        printf 'module %s\n\ngo %s\n' "$module" "${version#go}" > "$project/go.mod"
        options=(-C "$source")
        input=(-module "$module" .)
        reference=.
    else
        file=${source##*/}
        reference=${file%.mgo}.go
        cp "$source" "$project/$reference"
    fi
    # The temporary module has no revision of its own.
    local -a build=(env GOWORK=off GOTOOLCHAIN="$version"
        go -C "$project" build -buildvcs=false -o "$scratch/oracle" "$reference")
    if [[ "$source" == "$corpus"/invalid/* ]]; then
        expect_diagnostic "$reference" "${build[@]}"
        expect_diagnostic "$file" "$mini" check "$source"
        for level in 0 1 2; do
            expect_diagnostic "$file" "$mini" build -O "$level" -o "$scratch/image" "$source"
        done
        return
    fi
    "$mini" "${options[@]}" check "${input[@]}"
    # Keep toolchain diagnostics separate from the program's stdout and stderr.
    if ! "${build[@]}"; then
        printf '%s failed to build %s\n' "$version" "$source" >&2
        return 1
    fi
    if ! (cd "$project" && "$scratch/oracle") > "$scratch/expected" 2>&1; then
        printf '%s failed to run %s\n' "$version" "$source" >&2
        cat "$scratch/expected" >&2
        return 1
    fi
    for level in 0 1 2; do
        if ! "$mini" "${options[@]}" run -O "$level" "${input[@]}" > "$scratch/actual" 2>&1; then
            printf 'Mini-Go failed to run %s at O%s\n' "$source" "$level" >&2
            cat "$scratch/actual" >&2
            return 1
        fi
        if ! diff -u "$scratch/expected" "$scratch/actual"; then
            printf '%s differs from %s at O%s\n' "$source" "$version" "$level" >&2
            return 1
        fi
    done
}

count=0
for source in "$corpus"/{valid,invalid,upstream-go*}/*.mgo "$corpus"/{projects,vm}/*/; do
    source=${source%/}
    relative=${source#"$corpus"/}
    if [[ "$relative" == "$filter"* || "${source##*/}" == *"$filter"* ]]; then
        compare "$source"
        count=$((count+1))
    fi
done
if ((count == 0)); then
    printf 'No Go language case matched %s\n' "$filter" >&2
    exit 1
fi
printf 'Go language oracle passed for %d cases at O0/O1/O2\n' "$count"
