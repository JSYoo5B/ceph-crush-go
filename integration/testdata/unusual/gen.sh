#!/bin/bash
# Records how stock crushtool treats rules and tunables outside the encoding
# the pinned releases define. Run it inside a pinned Ceph image with this directory at /v:
#
#   docker run --rm -v "$PWD:/v" --entrypoint bash \
#     "$IMAGE" /v/gen.sh
#
# IMAGE is an official one listed in integration/releases.json. The committed
# output comes from Tentacle.
#
# The compiler refuses such maps, so each case edits the compiled map.txt. The
# edits replace whole steps, marked by their unusual set_choose_tries values,
# or the type of a rule or a tunable. Every case directory receives map.bin and
# mappings.txt with a "# <arguments>" header per run. A run that crashes or
# exceeds its time limit leaves "exit <status>" instead of mappings.
set -euo pipefail
cd /v
crushtool --version > version.txt 2>&1 || ceph --version > version.txt
runs=("--rule 0 --num-rep 3" "--rule 1 --num-rep 3" "--rule 1 --num-rep 5")
input=map.txt
if grep -Eq '^ceph version (17|18)\.' version.txt; then
  sed '/^rule msr {/,/^}/d' map.txt > /tmp/classic.txt
  input=/tmp/classic.txt
else
  runs+=("--rule 2 --num-rep 3")
fi
crushtool -c "$input" -o /tmp/map.bin
python3 - <<'PY'
import os, struct
base = open('/tmp/map.bin', 'rb').read()

def replace(data, old, new):
    assert data.count(old) == 1, (old, data.count(old))
    return data.replace(old, new)

def step(op, arg1=0, arg2=0):
    return struct.pack('<Iii', op, arg1, arg2)

NOOP, TAKE, EMIT = 0, 1, 4
SET_TRIES, CHOOSE_MSR = 8, 16
first, second = step(SET_TRIES, 1111), step(SET_TRIES, 1112)

def edited(a=step(NOOP), b=step(NOOP)):
    return replace(replace(base, first, a), second, b)

plain = edited()
msr_take = step(TAKE, -1) + step(CHOOSE_MSR, 3, 1)
algs = struct.pack('<IIIIBBIB', 0, 0, 50, 1, 1, 1, 54, 1)

def tunables(straw_calc, allowed):
    return replace(plain, algs, struct.pack('<IIIIBBIB', 0, 0, 50, 1, 1, straw_calc, allowed, 1))

def rule_type(typ):
    # Rule 1 has six steps. Its header is the step count, ID, type and sizes.
    i = plain.index(struct.pack('<IBB', 6, 1, 1) )
    assert plain.count(struct.pack('<IBB', 6, 1, 1)) == 1
    return plain[:i + 5] + bytes([typ]) + plain[i + 6:]

cases = {
    'unedited': plain,
    # The first take stays in effect.
    'take-missing-bucket': edited(step(TAKE, -9)),
    'take-absent-device': edited(step(TAKE, 50)),
    # Nothing is selected when the second emit runs.
    'take-missing-last': edited(b=step(TAKE, -9)),
    'take-device-last': edited(b=step(TAKE, 5)),
    'unknown-op': edited(step(5, 3, 1)),
    'future-op': edited(step(40, 3, 1)),
    'msr-op-in-classic-rule': edited(step(CHOOSE_MSR, 3, 1)),
    'unknown-rule-type': rule_type(2),
    'future-rule-type': rule_type(9),
    'straw-calc-version': tunables(7, 54),
    'allowed-algs': tunables(1, 0xffffff00 | 54),
}
if msr_take in plain:
    cases['msr-take-missing'] = replace(plain, msr_take, step(TAKE, -9) + step(CHOOSE_MSR, 3, 1))
for name, data in cases.items():
    os.makedirs('cases/' + name, exist_ok=True)
    open('cases/' + name + '/map.bin', 'wb').write(data)
PY
for dir in cases/*/; do
	: > "$dir/mappings.txt"
	for args in "${runs[@]}"; do
		args="$args --min-x 0 --max-x 63"
		echo "# $args" >> "$dir/mappings.txt"
		status=0
		# shellcheck disable=SC2086
		timeout 20 crushtool -i "$dir/map.bin" --test --show-mappings $args > /tmp/out 2>&1 || status=$?
		grep '^CRUSH rule' /tmp/out >> "$dir/mappings.txt" || true
		[ "$status" = 0 ] || echo "exit $status" >> "$dir/mappings.txt"
	done
done
