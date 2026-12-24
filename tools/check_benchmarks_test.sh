#!/usr/bin/env bash
# Runs check_benchmarks.sh on throwaway modules and checks which packages it
# reports. Run from the repository root.
set -euo pipefail

check=$PWD/tools/check_benchmarks.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
printf 'module example.test/m\n\ngo 1.25.0\n' >go.mod

# expect <name> <expected output, empty for success> checks package p.
expect() {
	local name=$1 want=$2 got status=0 want_status=0
	[[ -z "$want" ]] || want_status=1
	got=$(bash "$check" 2>&1) || status=$?
	if [[ "$got" != "$want" || "$status" != "$want_status" ]]; then
		printf 'FAIL %s: exit %s\n got: %s\nwant: %s\n' "$name" "$status" "$got" "$want" >&2
		exit 1
	fi
	echo "ok   $name"
}
package() {
	rm -rf p
	mkdir p
	printf '%s\n' "$1" 'package p' >p/p.go
	printf 'package p\n\nimport "testing"\n\n%s\n' "$2" >p/p_test.go
}
unused='func TestX(t *testing.T) {}'
missing='benchmarks: example.test/m/p: no benchmark and no //benchmark:none reason'

package '' "$unused"
expect 'missing benchmark' "$missing"
package '' 'func Benchmarking(t *testing.T) {}'
expect 'similar name' "$missing"
package '' 'func BenchmarkX(b *testing.B) {}'
expect 'benchmark' ''
package '//benchmark:none holds constants only' "$unused"
expect 'stated reason' ''
package '//benchmark:none' "$unused"
expect 'empty reason' 'benchmarks: example.test/m/p: //benchmark:none needs a reason'
package '//benchmark:none holds constants only' 'func BenchmarkX(b *testing.B) {}'
expect 'outdated reason' 'benchmarks: example.test/m/p: has a benchmark; remove //benchmark:none'
printf 'not go\n' >p/p.go
if bash "$check" >/dev/null 2>&1; then
	echo 'FAIL broken package: the check passed' >&2
	exit 1
fi
echo 'ok   broken package'
