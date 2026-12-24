#!/bin/bash
# Records OSDMap vectors from a disposable stock cluster that is upgraded
# daemon by daemon. Run it on a Linux Docker host:
#
#   bash upgrade.sh OUT squid=IMAGE tentacle=IMAGE umbrella=IMAGE
#
# Each IMAGE is the official quay.io/ceph/ceph image of that release, with the
# digest listed in integration/native_test.go.
#
# The cluster starts on the first release and moves to each following one.
# Every daemon runs in a container of its own image. The containers share one
# network namespace without outside access and one volume. A run takes about
# 15 minutes and removes its containers and volume.
#
# OUT receives the files gen.sh describes, with these differences:
#
#   version.txt     one version string per release, in upgrade order
#   all.tar.gz      every epoch from the last changes before the first upgrade
#                   on. Dumps and placement come from the tools of the last
#                   release. checks.txt tells whether the tools of the earlier
#                   releases compute the same placement, which they cannot
#                   do once a map requires a release they do not know.
#   vectors.tar.gz  the epochs of the steps marked with keep, each with the
#                   epoch before it
set -uo pipefail
[ $# -ge 3 ] || { echo "usage: upgrade.sh OUT RELEASE=IMAGE RELEASE=IMAGE..." >&2; exit 2; }
mkdir -p "$1"
out=$(cd "$1" && pwd)
shift
releases=()
declare -A image
for a; do releases+=("${a%%=*}"); image[${a%%=*}]=${a#*=}; done
last=${releases[-1]}
name=crush-upgrade-$$
fsid=00000000-0000-4000-8000-000000000001
: > "$out/version.txt"
: > "$out/events.txt"
: > "$out/checks.txt"

cleanup() {
	docker ps -aq --filter "label=$name" | xargs -r docker rm -f > /dev/null
	docker volume rm "$name" > /dev/null 2>&1
}
trap cleanup EXIT
trap 'exit 1' INT TERM
die() { echo "upgrade: $*" >&2; exit 1; }

# start NAME RELEASE COMMAND... runs a container in the cluster.
start() {
	local n=$1 r=$2
	shift 2
	docker run -d --pull never --name "$name-$n" --label "$name" --network "container:$name-net" \
		-e CEPH_CONF=/s/ceph.conf -v "$name:/s" --entrypoint "$1" "${image[$r]}" "${@:2}" > /dev/null || die "start $n"
}
stop() { docker stop -t 60 "$name-$1" > /dev/null && docker rm "$name-$1" > /dev/null; }
tool() { docker exec -i "$name-tools-$cli" "$@"; }
c() { tool timeout -k 5 60 ceph --connect-timeout 20 "$@"; }
sh_() { tool bash -c "$1"; }

docker volume create "$name" > /dev/null || die volume
docker run -d --pull never --name "$name-net" --label "$name" --network none --hostname node0 \
	--sysctl net.ipv6.conf.lo.disable_ipv6=0 --entrypoint sleep "${image[${releases[0]}]}" infinity > /dev/null || die network
for r in "${releases[@]}"; do
	start "tools-$r" "$r" sleep infinity
	docker exec "$name-tools-$r" ceph --version >> "$out/version.txt"
done
cli=${releases[0]}

tool tee /s/ceph.conf > /dev/null <<CONF
[global]
fsid = $fsid
mon host = [v2:127.0.0.1:3300,v1:127.0.0.1:6789] [v2:127.0.0.1:3301,v1:127.0.0.1:6790] [v2:127.0.0.1:3302,v1:127.0.0.1:6791]
mon initial members = a,b,c
public addr = 127.0.0.1
auth cluster required = none
auth service required = none
auth client required = none
auth allow insecure global id reclaim = false
keyring = /s/keyring
run dir = /s/run
admin socket = /s/run/\$name.asok
osd objectstore = bluestore
bluestore block size = 2147483648
bluestore block db create = false
bluestore block wal create = false
osd memory target = 939524096
osd op num shards = 1
osd crush update on start = false
osd crush chooseleaf type = 1
osd pool default size = 3
osd pool default min size = 1
osd pool default pg num = 8
osd pool default pgp num = 8
osd pool default pg autoscale mode = off
mon allow pool delete = true
mon allow pool size one = true
mon osd down out interval = 0
mon max pg per osd = 2000
mgr pool = false
mgr initial modules =
osd heartbeat grace = 60
ms bind ipv6 = false
log to stderr = true
log to file = false
mon cluster log to file = false
[mon]
mon data = /s/mon.\$id
[mgr]
mgr data = /s/mgr.\$id
[osd]
osd data = /s/osd.\$id
CONF
sh_ "set -e
mkdir -p /s/run /s/mgr.x
ceph-authtool --create-keyring /s/keyring --gen-key -n mon. --cap mon 'allow *'
ceph-authtool /s/keyring --gen-key -n client.admin --cap mon 'allow *' --cap osd 'allow *' --cap mgr 'allow *'
monmaptool --create --fsid $fsid --addv a '[v2:127.0.0.1:3300,v1:127.0.0.1:6789]' \
  --addv b '[v2:127.0.0.1:3301,v1:127.0.0.1:6790]' --addv c '[v2:127.0.0.1:3302,v1:127.0.0.1:6791]' /s/monmap
for m in a b c; do ceph-mon --mkfs -i \$m --monmap /s/monmap --keyring /s/keyring; done" > /dev/null 2>&1 || die "MON setup"

# setup CMD... runs a change before the recorded epochs.
setup() {
	local text
	text=$(c "$@" 2>&1) || die "$*: $text"
}
epoch() { c osd dump --format json 2>/dev/null | jq .epoch; }
waitfor() { # seconds, command...
	local n=$1
	shift
	for _ in $(seq 1 "$n"); do "$@" > /dev/null 2>&1 && return 0; sleep 1; done
	die "timed out: $*"
}
quorum() { [ "$(c quorum_status --format json | jq '.quorum|length')" = 3 ]; }
isup() { c osd dump --format json | jq -e ".osds[]|select(.osd==$1)|.up==1"; }

# step CMD... runs a change and records the epochs it created.
step() {
	local before after status=ok text cmd="$*"
	before=$(epoch)
	text=$("$@" 2>&1) || status=refused
	sleep 1.2
	after=$(epoch)
	[ -n "$after" ] || die "no MON answers after: $cmd"
	cmd=${cmd#c }
	if [ "$after" -gt "$before" ]; then
		echo "$((before + 1))-$after $status $cmd" >> "$out/events.txt"
	else
		echo "- $status $cmd" >> "$out/events.txt"
	fi
	[ "$status" = ok ] || echo "refused: $cmd: $(echo "$text" | tail -1)" >&2
}
# keep CMD... does the same and stores the epochs in vectors.tar.gz.
kept=
keep() {
	local before
	before=$(epoch)
	step "$@"
	kept+=" $(seq -s ' ' "$before" "$(epoch)")"
}
settle() {
	for _ in $(seq 1 "${1:-40}"); do
		c pg stat --format json 2>/dev/null |
			jq -e '[.pg_summary.num_pg_by_state[]|select(.name|test("peering|creating|unknown|activating|recover|backfill|premerge"))]|length==0' > /dev/null && return 0
		sleep 1
	done
}
id() { c osd pool ls detail --format json | jq -r ".[]|select(.pool_name==\"$1\")|.pool_id"; }
up() { c pg map "$1" --format json | jq -r '.up[]'; }
reversed() { up "$1" | tac | tr '\n' ' '; }

runmon() { start "mon$1" "$2" ceph-mon -f -i "$1"; }
runosd() { start "osd$1" "$2" ceph-osd -f -i "$1"; }
upgrademon() { stop "mon$1"; runmon "$1" "$2"; waitfor 90 quorum; }
upgradeosd() { stop "osd$1"; waitfor 60 isdown "$1"; runosd "$1" "$2"; waitfor 120 isup "$1"; }
isdown() { ! isup "$1"; }
upgrademgr() { stop mgr; start mgr "$1" ceph-mgr -f -i x; }

for m in a b c; do runmon $m "$cli"; done
waitfor 60 quorum
start mgr "$cli" ceph-mgr -f -i x

# Six OSDs on three hosts in two racks with two device classes.
for r in r0 r1; do setup osd crush add-bucket $r rack; setup osd crush move $r root=default; done
for h in 0 1 2; do setup osd crush add-bucket h$h host; setup osd crush move h$h rack=r$((h / 2)) root=default; done
for i in 0 1 2 3 4 5; do
	uuid=00000000-0000-4000-8000-00000000010$i
	setup osd new $uuid $i
	sh_ "mkdir -p /s/osd.$i && ceph-osd -i $i --mkfs --osd-uuid $uuid" > /dev/null 2>&1 || die "mkfs osd.$i"
	runosd $i "$cli"
	waitfor 60 isup $i
	setup osd crush set osd.$i 1.0 host=h$((i / 2))
	setup osd crush rm-device-class osd.$i
	setup osd crush set-device-class "$([ $((i % 2)) = 0 ] && echo ssd || echo hdd)" osd.$i
done
setup balancer off
setup osd set-require-min-compat-client squid --yes-i-really-mean-it

# Pools and settings that the upgrade has to preserve.
setup osd erasure-code-profile set ec21 k=2 m=1 crush-failure-domain=host
setup osd erasure-code-profile set msr k=2 m=2 crush-failure-domain=host crush-num-failure-domains=2 crush-osds-per-failure-domain=2
setup osd crush rule create-replicated ssdrule default host ssd
for p in "rep 8 8 replicated" "legacy 8 8 replicated" "ssd 8 8 replicated ssdrule --size 2" "ec 8 8 erasure ec21" "ecopt 8 8 erasure ec21" "msr 8 8 erasure msr"; do
	# shellcheck disable=SC2086
	setup osd pool create $p
done
setup osd pool set legacy hashpspool false --yes-i-really-mean-it
setup osd crush tunables bobtail
settle
rep=$(id rep) ec=$(id ec) ecopt=$(id ecopt)
if [ "${releases[0]}" != squid ]; then
	setup osd erasure-code-profile set ec21map k=2 m=1 mapping=_DD crush-failure-domain=host
	setup osd pool create ecmap 4 4 erasure ec21map
	setup osd pool set ecmap allow_ec_optimizations true
	setup osd pool set ecopt allow_ec_optimizations true
	settle
fi

first=$(($(epoch) + 1))
echo "$first- start of the recorded epochs, all daemons on ${releases[0]}" >> "$out/events.txt"
step c osd crush weight-set create-compat
step c osd crush weight-set reweight-compat osd.0 0.7
# Older bucket algorithms through an edited map.
legacycrush() {
	sh_ 'ceph osd getcrushmap -o /s/cr.bin && crushtool -d /s/cr.bin -o /s/cr.txt &&
		awk '"'"'/^host h0 /{a="list"} /^host h1 /{a="tree"} /^host h2 /{a="straw"} /^(root|rack) /{a=""} a!=""&&/alg straw2/{sub("straw2",a)} {print}'"'"' /s/cr.txt > /s/cr2.txt &&
		crushtool -c /s/cr2.txt -o /s/cr2.bin && ceph osd setcrushmap -i /s/cr2.bin'
}
step legacycrush
settle
step c osd reweight 1 0.5
step c osd primary-affinity 2 0.5
first_up=$(up "$rep.1" | head -1)
step c osd pg-upmap-items "$rep.1" "$first_up" $((first_up ^ 1))
# shellcheck disable=SC2046
step c osd pg-upmap "$rep.2" $(reversed "$rep.2")
step c osd pg-upmap-primary "$rep.3" "$(up "$rep.3" | sed -n 2p)"
first_up=$(up "$ec.1" | head -1)
step c osd pg-upmap-items "$ec.1" "$first_up" $((first_up ^ 1))
settle

# override POOLID sets temporary mappings, which OSDs clear after peering.
override() {
	# shellcheck disable=SC2046
	step c osd pg-temp "$rep.4" $(reversed "$rep.4")
	step c osd primary-temp "$rep.5" "$(up "$rep.5" | tail -1)"
	# shellcheck disable=SC2046
	step c osd pg-temp "$1.2" $(up "$1.2")
	step c osd primary-temp "$1.3" "$(up "$1.3" | tail -1)"
	step c osd rm-primary-temp "$1.3"
	keep c osd rm-primary-temp "$rep.5"
}
override "$ec"

pgs=8
from=${releases[0]}
for to in "${releases[@]:1}"; do
	keep upgrademon a "$to"
	keep c osd reweight 1 0.6
	step upgrademon b "$to"
	step upgrademon c "$to"
	step upgrademgr "$to"
	cli=$to
	step c osd pool create "mons-$to" 4 4 replicated
	for i in 0 1 2; do keep upgradeosd $i "$to"; done
	settle
	# Half of the OSDs run each release.
	step c osd require-osd-release "$to" # refused
	pgs=$((pgs + 2))
	keep c osd pool set rep pg_num $pgs
	step c osd pool set rep pgp_num $pgs
	settle 30
	step c osd reweight 1 0.5
	override "$ecopt"
	for i in 3 4 5; do step upgradeosd $i "$to"; done
	settle
	step c osd primary-affinity 2 "$([ "$to" = "$last" ] && echo 0.25 || echo 0.75)"
	keep c osd require-osd-release "$to"
	settle
	c osd dump --format json | jq -e ".require_osd_release==\"$to\"" > /dev/null || die "still requires $from"
	keep c osd pool create "done-$to" 4 4 erasure ec21
	override "$ecopt"
	if [ "$from" = squid ]; then
		# Squid has neither feature. A mapping moves the data chunks.
		step c osd erasure-code-profile set ec21map k=2 m=1 mapping=_DD crush-failure-domain=host
		step c osd pool create ecmap 4 4 erasure ec21map
		keep c osd pool set ecmap allow_ec_optimizations true
		keep c osd pool set ecopt allow_ec_optimizations true
		settle
		override "$(id ecmap)"
	elif [ "$to" = umbrella ]; then
		# The step to Umbrella leaves the shard mapping of a pool empty.
		# Setting the flag again stores it.
		keep c osd pool set ecmap allow_ec_optimizations true
		settle
		override "$(id ecmap)"
	fi
	from=$to
done

step c osd pg-upmap-items "$rep.6" "$(up "$rep.6" | head -1)" $(($(up "$rep.6" | head -1) ^ 1))
step c osd rm-pg-upmap "$rep.2"
keep c osd crush tunables optimal
straw2() { sh_ 'ceph osd getcrushmap -o /s/cr.bin && crushtool -d /s/cr.bin -o /s/cr.txt && sed -i -E "s/alg (list|tree|straw)$/alg straw2/; s/alg (list|tree|straw)\t/alg straw2\t/" /s/cr.txt && crushtool -c /s/cr.txt -o /s/cr2.bin && ceph osd setcrushmap -i /s/cr2.bin'; }
keep straw2
settle
step c osd crush weight-set rm-compat
keep c osd pool delete legacy legacy --yes-i-really-really-mean-it
end=$(epoch)

sh_ "mkdir -p /s/v/{full,inc,dump,incdump,crush,pgs}
for e in \$(seq $first $end); do ceph osd getmap \$e -o /s/v/full/\$e.bin > /dev/null 2>&1 || echo \"full \$e: not available\"; done" >> "$out/checks.txt"
for d in osd0 osd1 osd2 osd3 osd4 osd5 mgr mona monb monc; do stop $d; done
sh_ '
cd /s/v
same=0
for e in $(seq '"$first $end"'); do
	ceph-kvstore-tool rocksdb /s/mon.a/store.db get osdmap $e out inc/$e.bin > /dev/null 2>&1 || echo "inc $e: not in the MON store"
	ceph-kvstore-tool rocksdb /s/mon.a/store.db get osdmap full_$e out /tmp/full > /dev/null 2>&1 &&
		cmp -s /tmp/full full/$e.bin && same=$((same + 1)) || echo "full $e: getmap differs from the MON store"
	cp full/$e.bin /tmp/m
	osdmaptool /tmp/m --dump json 2> /dev/null > dump/$e.json
	osdmaptool /tmp/m --test-map-pgs-dump-all 2> /dev/null | grep " raw (" > pgs/$e.txt
	ceph-dencoder type OSDMap::Incremental import inc/$e.bin decode dump_json > incdump/$e.json || echo "inc $e: ceph-dencoder failed"
	osdmaptool /tmp/m --export-crush /tmp/crush > /dev/null 2>&1
	crushtool -i /tmp/crush --dump > crush/$e.json
done
echo "epochs '"$first-$end"': $same full maps equal to the MON store"' >> "$out/checks.txt"
for r in "${releases[@]}"; do
	[ "$r" = "$last" ] && continue
	docker exec -i "$name-tools-$r" bash -s "$r" "$first" "$end" >> "$out/checks.txt" <<'CHECK'
same=0
for e in $(seq "$2" "$3"); do
	cp "/s/v/full/$e.bin" /tmp/m
	osdmaptool /tmp/m --test-map-pgs-dump-all 2> /dev/null | grep " raw (" | cmp -s - "/s/v/pgs/$e.txt" && same=$((same + 1)) || echo "pgs $e: osdmaptool of $1 differs"
done
echo "$same epochs with the same placement from osdmaptool of $1"
CHECK
done
# pack FILE EPOCH... stores the epochs. A CRUSH dump equal to the one before it
# is left out.
pack() {
	local file=$1
	shift
	docker exec -i "$name-tools-$cli" bash -s "$@" > "$out/$file" <<'PACK'
cd /s/v
prev=
for e; do
	echo full/$e.bin inc/$e.bin dump/$e.json incdump/$e.json pgs/$e.txt
	[ -n "$prev" ] && cmp -s crush/$e.json crush/$prev.json || { echo crush/$e.json; prev=$e; }
done | tr ' ' '\n' | sort > /tmp/files
tar --owner=0 --group=0 --numeric-owner --mtime=@0 -cf - -T /tmp/files | gzip -9n
PACK
}
# shellcheck disable=SC2046
pack all.tar.gz $(seq "$first" "$end")
# shellcheck disable=SC2046
pack vectors.tar.gz $(echo "$kept" | tr ' ' '\n' | awk -v first="$first" '$1 >= first' | sort -nu)
ls -l "$out" >&2
cat "$out/checks.txt" >&2
