#!/usr/bin/env bash
# Repository policy checks: dependencies, package boundaries, provenance
# wording and private execution-environment details. Run from the repository
# root. Prints every finding and exits non-zero if there is one.
set -euo pipefail

fail=0
report() {
	echo "policy: $*" >&2
	fail=1
}

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	mapfile -t files < <(git ls-files)
else
	mapfile -t files < <(find . -type f -not -path './.git/*' | sed 's|^\./||' | sort)
fi

product_go=()
text=()
for f in "${files[@]}"; do
	case "$f" in
	*.go) [[ "$f" == integration/* ]] || product_go+=("$f") ;;
	esac
	case "$f" in
	LICENSE | licenses/* | */testdata/*.json | */testdata/*.txt) ;;
	*) text+=("$f") ;;
	esac
done

# The product module has no requirements, no cgo and no forbidden dependency.
if grep -Eq '^[[:space:]]*require' go.mod; then
	report "go.mod declares requirements; the product module has no dependencies"
fi
if grep -nE '^import "C"|^[[:space:]]+"C"$|go-ceph|ceph-msgr-go|ceph-testcontainers-go|librados' "${product_go[@]}"; then
	report "forbidden import or reference in the product module"
fi

# crush imports no other package of this module.
for f in "${product_go[@]}"; do
	[[ "$f" == crush/* && "$f" != *_test.go ]] || continue
	if grep -n '"github.com/JSYoo5B/ceph-crush-go/' "$f"; then
		report "$f imports another package of this module"
	fi
done

# Provenance wording.
if grep -niE '(translat|port)ed from' "${text[@]}" | grep -v '^tools/check_policy.sh:\|^AGENTS.md:'; then
	report "describe behaviour as determined from the source, never translated or ported from it"
fi

# No references to upstream pull requests, issues or the tracker.
if grep -nE 'github\.com/ceph/ceph/(pull|issues)/|tracker\.ceph\.com|ceph/ceph#[0-9]' "${text[@]}" |
	grep -v '^tools/check_policy.sh:'; then
	report "upstream pull request, issue or tracker reference"
fi

# Private execution-environment details, including in vector files.
if grep -nIE '/Users/[A-Za-z]|/home/[a-z][a-z0-9_-]*/|/private/tmp/|\.innet\.|[a-z0-9-]\.local\b|\.lan\b' "${files[@]}" |
	grep -v '^tools/check_policy.sh:'; then
	report "private path or hostname"
fi

exit "$fail"
