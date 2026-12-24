#!/usr/bin/env bash
# Runs the integration tests that match a pattern and lists the result of each
# test, so that a skipped comparison is visible. Fails when no test passed.
# Run from the repository root:
#
#	CEPH_CRUSH_NATIVE=1 bash tools/native_test.sh '^TestLiveCRUSH$'
set -euo pipefail

log=$(mktemp)
trap 'rm -f "$log"' EXIT
status=0
go -C integration test -count=1 -timeout 50m -run "$1" -v . | tee "$log" || status=$?

results=$(grep -E '^--- (PASS|FAIL|SKIP): ' "$log" || true)
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
	printf '```\n%s\n```\n' "$results" >>"$GITHUB_STEP_SUMMARY"
fi
if ((status == 0)) && ! grep -q '^--- PASS: ' <<<"$results"; then
	echo "native_test: nothing was compared" >&2
	status=1
fi
exit "$status"
