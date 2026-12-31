#!/bin/bash
# Generates the V1 native vectors with the stock crushtool. Run it inside the
# pinned Ceph image with this directory mounted at /v:
#
#   docker run --rm -v "$PWD:/v" --entrypoint bash \
#     "$IMAGE" /v/gen.sh
#
# IMAGE is an official one listed in integration/releases.json. The committed
# output comes from Tentacle.
#
# Each case directory holds map.txt (compiled with crushtool -c) or
# build.txt (crushtool --build arguments), and tests.txt (one set of
# crushtool --test arguments per line). The script writes dump.json
# (crushtool --dump of the compiled map), map.bin (the compiled binary map,
# which also holds the algorithm-specific bucket data the dump omits) and
# mappings.txt (a "# <arguments>"
# header per tests.txt line followed by the --show-mappings lines).
#
# OUT redirects the outputs to another directory with the same case layout;
# MAX_X replaces --max-x 255 for range tests and preserves fixed inputs.
set -euo pipefail
src=/v
out=${OUT:-/v}
crushtool --version > "$out/version.txt" 2>&1 || ceph --version > "$out/version.txt"
classic=false
if grep -Eq '^ceph version (17|18)\.' "$out/version.txt"; then classic=true; fi
tmp=$(mktemp -d)
for dir in "$src"/cases/*/; do
  c=$(basename "$dir")
  # Quincy and Reef predate MSR. Keep the classic rules of the mixed large map.
  if $classic && [ "$c" = msr ]; then continue; fi
  mkdir -p "$out/cases/$c"
  if [ -f "$dir/build.txt" ]; then
    # shellcheck disable=SC2046
    crushtool --build $(cat "$dir/build.txt") -o "$tmp/map.bin" > /dev/null 2>&1
  else
    input="$dir/map.txt"
    if $classic; then
      sed '/^tunable msr_/d; /^rule msr_rack {/,/^}/d' "$input" > "$tmp/classic.txt"
      input="$tmp/classic.txt"
    fi
    crushtool -c "$input" -o "$tmp/map.bin"
  fi
  crushtool -i "$tmp/map.bin" --dump > "$out/cases/$c/dump.json"
  cp "$tmp/map.bin" "$out/cases/$c/map.bin"
  : > "$out/cases/$c/mappings.txt"
  while read -r args; do
    [ -n "$args" ] || continue
    if [ -n "${MAX_X:-}" ]; then
      args=${args/--max-x 255/--max-x $MAX_X}
    fi
    echo "# $args" >> "$out/cases/$c/mappings.txt"
    # crushtool makes its stderr non-blocking. With 2>&1 stdout would share
    # that setting, and crushtool drops output while the pipe is full but
    # still exits with status 0.
    # shellcheck disable=SC2086
    crushtool -i "$tmp/map.bin" --test --show-mappings $args | grep '^CRUSH rule' >> "$out/cases/$c/mappings.txt"
  done < "$dir/tests.txt"
done
rm -rf "$tmp"
