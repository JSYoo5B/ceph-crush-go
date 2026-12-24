#!/usr/bin/env bash
# Lists product packages that have neither a benchmark nor a stated reason.
# Run from the root of the module to check. A package without a meaningful
# workload states the reason in one of its non-test Go files:
#
#	//benchmark:none <reason>
#
# Prints every finding and exits non-zero if there is one.
set -euo pipefail

fail=0
report() {
	echo "benchmarks: $*" >&2
	fail=1
}

packages=$(go list -f '{{.ImportPath}}{{"\t"}}{{.Dir}}' ./...)
while IFS=$'\t' read -r path dir; do
	tests=() sources=()
	for f in "$dir"/*.go; do
		case "$f" in
		*_test.go) tests+=("$f") ;;
		*) sources+=("$f") ;;
		esac
	done
	has=0 exempt=0
	if ((${#tests[@]})) && grep -Eq '^func Benchmark([^a-z(][A-Za-z0-9_]*)?\(' "${tests[@]}"; then
		has=1
	fi
	if ((${#sources[@]})) && grep -Eq '^//benchmark:none([[:space:]]|$)' "${sources[@]}"; then
		exempt=1
		if ! grep -Eq '^//benchmark:none[[:space:]]+[^[:space:]]' "${sources[@]}"; then
			report "$path: //benchmark:none needs a reason"
		fi
	fi
	case "$has$exempt" in
	00) report "$path: no benchmark and no //benchmark:none reason" ;;
	11) report "$path: has a benchmark; remove //benchmark:none" ;;
	esac
done <<<"$packages"

exit "$fail"
