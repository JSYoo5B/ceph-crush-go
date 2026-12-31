#!/bin/bash
# Read stock placement from one exported map. Extra arguments such as
# --mark-out must apply to every invocation.
dump_pgs() {
	local release=$1 map=$2 pool count seed pg
	shift 2
	if [[ $release != quincy ]]; then
		osdmaptool "$map" "$@" --test-map-pgs-dump-all 2>/dev/null | awk '/ raw \(/'
		return
	fi

	# Quincy counts acting OSDs after printing each PG. An unfilled EC
	# shard can stop that count and truncate the dump. The single-PG
	# command prints the same mapping without collecting statistics.
	osdmaptool "$map" --dump json 2>/dev/null | jq -r '.pools[] | [.pool, .pg_num] | @tsv' |
		while read -r pool count; do
			for ((seed=0; seed<count; seed++)); do
				printf -v pg '%d.%x' "$pool" "$seed"
				osdmaptool "$map" "$@" --test-map-pg "$pg" 2>/dev/null | grep ' raw (' || return 1
			done
		done
}
