#!/usr/bin/env bash
# Checks the selections of native_matrix.sh that need no network. Run from the
# repository root.
set -euo pipefail

matrix=tools/native_matrix.sh
releases=integration/releases.json

# expect <name> <expected versions, or fail> <arguments...>
expect() {
	local name=$1 want=$2 got
	shift 2
	if got=$(bash "$matrix" "$@" 2>/dev/null); then
		got=$(jq -r 'map(.version) | join(" ")' <<<"$got")
	else
		got=fail
	fi
	if [[ "$got" != "$want" ]]; then
		printf 'FAIL %s: got %s, want %s\n' "$name" "$got" "$want" >&2
		exit 1
	fi
	echo "ok   $name"
}
versions=$(jq -r 'map(.image | capture(":v(?<v>[0-9.]+)@").v) | join(" ")' "$releases")
name=$(jq -r '.[0].name' "$releases")
first=${versions%% *}

expect "all releases" "$versions" all
expect "one release" "$first" "$name"
expect "pinned version" "$first" "$first"
expect "duplicate" "$first" "$name" "$first"
expect "unknown release" fail nosuch
expect "unsupported version" fail 1.2.3
expect "partial version" fail 20.2
expect "empty selection" fail
