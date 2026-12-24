#!/usr/bin/env bash
# Compares the benchmarks of two commits. Run from the repository root:
#
#	bash tools/bench_compare.sh [-b regexp] [-n rounds] [-t benchtime] [-o dir] BASE HEAD PACKAGE...
#
# PACKAGE is a directory such as ./crush. Each commit is extracted to a
# temporary directory, so the working tree and uncommitted changes play no
# part. The test binaries are built first. Each round then runs both commits
# once, and the order alternates between rounds so that drift of the machine
# affects both. The output directory receives base.txt and head.txt in Go
# benchmark format, environment.txt and, when benchstat is installed,
# comparison.txt.
set -euo pipefail

usage() {
	echo "usage: bash tools/bench_compare.sh [-b regexp] [-n rounds] [-t benchtime] [-o dir] BASE HEAD PACKAGE..." >&2
	exit 2
}

bench=. rounds=10 benchtime=1s out=
while getopts b:n:t:o: opt; do
	case "$opt" in
	b) bench=$OPTARG ;;
	n) rounds=$OPTARG ;;
	t) benchtime=$OPTARG ;;
	o) out=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
(($# >= 3)) && [[ "$rounds" =~ ^[1-9][0-9]*$ ]] || usage
base=$(git rev-parse --verify "$1^{commit}")
head=$(git rev-parse --verify "$2^{commit}")
shift 2

root=$(git rev-parse --show-toplevel)
if [[ -z "$out" ]]; then
	out=$(mktemp -d)
else
	mkdir -p "$out"
	out=$(cd "$out" && pwd -P)
	if [[ "$out/" == "$(cd "$root" && pwd -P)/"* ]]; then
		echo "bench_compare: the output directory must be outside the repository" >&2
		exit 1
	fi
fi
if [[ -e "$out/base.txt" || -e "$out/head.txt" ]]; then
	echo "bench_compare: $out already holds results" >&2
	exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for side in base head; do
	mkdir -p "$tmp/$side"
	git -C "$root" archive "${!side}" | tar -x -C "$tmp/$side"
	i=0
	for pkg; do
		(cd "$tmp/$side" && go test -c -o "$tmp/$side.$i.test" "$pkg")
		if [[ ! -e "$tmp/$side.$i.test" ]]; then
			echo "bench_compare: $pkg has no tests at $side" >&2
			exit 1
		fi
		i=$((i + 1))
	done
	: >"$out/$side.txt"
done

for pkg; do
	if ! diff -q <(cd "$tmp/base/$pkg" && cat -- *_test.go) <(cd "$tmp/head/$pkg" && cat -- *_test.go) >/dev/null; then
		echo "bench_compare: test files of $pkg differ between the commits; check that the workload is the same" >&2
	fi
done

{
	echo "base: $base"
	echo "head: $head"
	echo "packages: $*"
	echo "benchmarks: $bench"
	echo "rounds: $rounds"
	echo "benchtime: $benchtime"
	echo "go: $(cd "$tmp/head" && go version)"
	echo "GOMAXPROCS: ${GOMAXPROCS:-default}"
	echo "GOGC: ${GOGC:-default}"
	echo "GOMEMLIMIT: ${GOMEMLIMIT:-default}"
	echo "load before: $(uptime | sed 's/.*load average/load average/')"
} >"$out/environment.txt"

run() {
	local side=$1 i=0 pkg
	shift
	for pkg; do
		(cd "$tmp/$side/$pkg" && "$tmp/$side.$i.test" -test.run '^$' -test.bench "$bench" \
			-test.benchtime "$benchtime" -test.benchmem -test.timeout 0) >>"$out/$side.txt"
		i=$((i + 1))
	done
}
for ((round = 1; round <= rounds; round++)); do
	echo "round $round of $rounds" >&2
	if ((round % 2)); then
		run base "$@"
		run head "$@"
	else
		run head "$@"
		run base "$@"
	fi
done
if ! grep -q '^Benchmark' "$out/base.txt" || ! grep -q '^Benchmark' "$out/head.txt"; then
	echo "bench_compare: no benchmark matched on at least one side" >&2
	exit 1
fi
echo "load after: $(uptime | sed 's/.*load average/load average/')" >>"$out/environment.txt"
grep -m1 '^cpu:' "$out/head.txt" >>"$out/environment.txt" || true

if command -v benchstat >/dev/null; then
	benchstat "$out/base.txt" "$out/head.txt" | tee "$out/comparison.txt"
else
	echo "bench_compare: benchstat is not installed; compare base.txt and head.txt with it" >&2
fi
echo "results: $out"
