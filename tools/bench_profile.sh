#!/usr/bin/env bash
# Profiles benchmarks of one package in the working tree. Run from the
# repository root:
#
#	bash tools/bench_profile.sh [-t benchtime] [-o dir] PACKAGE REGEXP
#
# CPU, heap and contention are collected in separate runs because each
# recording changes the timing of the others. The output directory receives
# the test binary, cpu.out, mem.out, mutex.out, block.out and gc.txt with a
# GC trace.
set -euo pipefail

usage() {
	echo "usage: bash tools/bench_profile.sh [-t benchtime] [-o dir] PACKAGE REGEXP" >&2
	exit 2
}

benchtime=2s out=
while getopts t:o: opt; do
	case "$opt" in
	t) benchtime=$OPTARG ;;
	o) out=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
(($# == 2)) || usage
pkg=$1 bench=$2

if [[ -z "$out" ]]; then
	out=$(mktemp -d)
else
	mkdir -p "$out"
	out=$(cd "$out" && pwd -P)
	if [[ "$out/" == "$(cd "$(git rev-parse --show-toplevel)" && pwd -P)/"* ]]; then
		echo "bench_profile: the output directory must be outside the repository" >&2
		exit 1
	fi
fi

go test -c -o "$out/bench.test" "$pkg"
run() {
	(cd "$pkg" && "$out/bench.test" -test.run '^$' -test.bench "$bench" -test.benchtime "$benchtime" \
		-test.benchmem -test.timeout 0 -test.outputdir "$out" "$@")
}
run -test.cpuprofile cpu.out | tee "$out/cpu.txt"
if ! grep -q '^Benchmark' "$out/cpu.txt"; then
	echo "bench_profile: no benchmark matched $bench" >&2
	exit 1
fi
run -test.memprofile mem.out -test.memprofilerate 4096 >/dev/null
run -test.mutexprofile mutex.out -test.blockprofile block.out >/dev/null
GODEBUG=gctrace=1 run >/dev/null 2>"$out/gc.txt"
echo "profiles: $out"
echo "inspect: go tool pprof -top $out/bench.test $out/cpu.out"
