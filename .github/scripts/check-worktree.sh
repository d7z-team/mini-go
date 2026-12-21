#!/usr/bin/env bash
set -euo pipefail

changes=$(git status --porcelain=v1 --untracked-files=all)
if [[ -n "$changes" ]]; then
	printf '%s\n' "$changes" >&2
	git diff HEAD >&2
	exit 1
fi
