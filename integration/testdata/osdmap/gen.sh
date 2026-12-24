#!/bin/bash
# Records OSDMap vectors from a disposable stock cluster. The cluster runs in
# one container of a pinned official Ceph image and uses loopback addresses only:
#
#   docker run --rm --network none --hostname node0 \
#     --sysctl net.ipv6.conf.lo.disable_ipv6=0 \
#     -v "$PWD/gen.sh:/gen.sh:ro" -v "$OUT:/out" --entrypoint bash \
#     quay.io/ceph/ceph:v20.2.4@sha256:6bb1c8a42fbc0bf87938946990b65174466997bc11c31eb5a323225a779fd8f9 /gen.sh
#
# integration/native_test.go lists the images of the other releases.
#
# Run it in the background or under a time limit. A run takes several minutes.
# It writes to /out:
#
#   version.txt     stock version string
#   events.txt      "<first epoch>-<last epoch> <status> <command>" for each
#                   change. Status is ok or refused. A dash instead of epochs
#                   means the command created no epoch. Epochs between two
#                   events come from daemons (boot, peering, pg_num steps).
#   checks.txt      byte comparisons between sources of the same map. Review
#                   it and leave it out of the repository.
#   vectors.tar.gz  full/N.bin   full map of epoch N, from ceph osd getmap
#                   inc/N.bin    incremental from epoch N-1 to N, from the
#                                MON store
#                   dump/N.json  osdmaptool --dump json of full/N.bin
#                   incdump/N.json  ceph-dencoder dump of inc/N.bin
#                   crush/N.json crushtool --dump of the embedded CRUSH map,
#                                stored only when it differs from the
#                                previous stored one
#                   pgs/N.txt    osdmaptool --test-map-pgs-dump-all of
#                                full/N.bin
#
# FSIDs, epochs with peering changes, timestamps and nonces differ between
# runs. Regenerate a release as a whole.
set -uo pipefail
out=/out
work=/tmp/v
fsid=00000000-0000-4000-8000-000000000001
mkdir -p "$out" "$work"/{full,inc,dump,incdump,crush,pgs} /etc/ceph /var/run/ceph /d/mon /d/mgr
ceph --version > "$out/version.txt"
: > "$out/events.txt"
: > "$out/checks.txt"

cat > /etc/ceph/ceph.conf <<CONF
[global]
fsid = $fsid
mon host = [v2:127.0.0.1:3300,v1:127.0.0.1:6789]
mon initial members = a
public addr = 127.0.0.1
auth cluster required = none
auth service required = none
auth client required = none
auth allow insecure global id reclaim = false
osd objectstore = bluestore
bluestore block size = 2147483648
bluestore block db create = false
bluestore block wal create = false
osd memory target = 939524096
osd op num shards = 1
osd crush chooseleaf type = 1
osd crush update on start = false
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
log to stderr = false
log to file = false
mon cluster log to file = false
ms bind ipv6 = false
[mon.a]
mon data = /d/mon
log to file = true
log file = /tmp/mon.log
[mgr.x]
mgr data = /d/mgr
[osd]
osd data = /d/osd.\$id
CONF

die() { echo "gen: $*" >&2; exit 1; }
c() { timeout 60 ceph --connect-timeout 20 "$@"; }
epoch() { c osd dump --format json 2>/dev/null | jq .epoch; }

# step CMD... runs a change and records the epochs it created.
last=0
step() {
	local before after status=ok text
	before=$(epoch)
	text=$("$@" 2>&1) || status=refused
	sleep 1.2
	after=$(epoch)
	[ -n "$after" ] || die "the MON stopped during: $*: $(grep -A25 -E 'ceph_assert|Caught signal|terminate called' /tmp/mon.log | grep -v rocksdb | cut -c1-200 | head -45)"
	local cmd="$*"
	cmd=${cmd#c }
	if [ "$after" -gt "$before" ]; then
		echo "$((before + 1))-$after $status $cmd" >> "$out/events.txt"
	else
		echo "- $status $cmd" >> "$out/events.txt"
	fi
	[ "$status" = ok ] || echo "refused: $cmd: $(echo "$text" | tail -1)" >&2
	last=$after
}

settle() {
	local i
	for i in $(seq 1 "${1:-40}"); do
		c pg stat --format json 2>/dev/null |
			jq -e '[.pg_summary.num_pg_by_state[]|select(.name|test("peering|creating|unknown|activating|recover|backfill|premerge"))]|length==0' > /dev/null && return 0
		sleep 1
	done
	return 0
}

startosd() { # id, extra options
	local id=$1
	shift
	ceph-osd -i "$id" "$@" || die "osd.$id"
	echo "$*" > "/d/osd.$id.args"
}
stoposd() {
	local pid
	pid=$(cat "/var/run/ceph/osd.$1.pid" 2>/dev/null) || return 0
	kill "$pid" 2>/dev/null
	while kill -0 "$pid" 2>/dev/null; do sleep 0.2; done
}
newosd() { # id, extra options
	local id=$1 uuid
	shift
	uuid=$(printf '00000000-0000-4000-8000-0000000001%02d' "$id")
	c osd new "$uuid" "$id" > /dev/null || die "osd new $id"
	mkdir -p "/d/osd.$id"
	ceph-osd -i "$id" --mkfs --osd-uuid "$uuid" > /dev/null 2>&1 || die "mkfs osd.$id"
	startosd "$id" --pid-file "/var/run/ceph/osd.$id.pid" "$@"
}

ceph-authtool --create-keyring /tmp/mon.keyring --gen-key -n mon. --cap mon 'allow *' > /dev/null
ceph-authtool /tmp/mon.keyring --gen-key -n client.admin --cap mon 'allow *' --cap osd 'allow *' --cap mgr 'allow *' > /dev/null
monmaptool --create --fsid "$fsid" --addv a '[v2:127.0.0.1:3300,v1:127.0.0.1:6789]' /tmp/monmap > /dev/null || die monmap
ceph-mon --mkfs -i a --monmap /tmp/monmap --keyring /tmp/mon.keyring || die "mon mkfs"
ceph-mon -i a --pid-file /var/run/ceph/mon.a.pid || die mon
cp /tmp/mon.keyring /etc/ceph/ceph.client.admin.keyring
for _ in $(seq 1 30); do c -s > /dev/null 2>&1 && break; sleep 1; done
epoch > /dev/null || die "MON is not ready"
ceph-mgr -i x --pid-file /var/run/ceph/mgr.x.pid || die mgr
release=$(ceph --version | awk '{print $5}')

echo "1-$(epoch) ok initial maps" >> "$out/events.txt"
# Six OSDs on three hosts in two racks. osd.4 binds msgr2 only, osd.5 IPv6 only.
for r in r0 r1; do
	step c osd crush add-bucket $r rack
	step c osd crush move $r root=default
done
for h in 0 1 2; do
	step c osd crush add-bucket h$h host
	step c osd crush move h$h rack=r$((h / 2)) root=default
done
for i in 0 1 2 3; do step newosd $i; done
step newosd 4 --ms_bind_msgr1=false
step newosd 5 --ms_bind_ipv4=false --ms_bind_ipv6=true --public_addr=::1 --cluster_addr=::1
for i in 0 1 2 3 4 5; do
	step c osd crush set osd.$i 1.0 host=h$((i / 2))
	step c osd crush rm-device-class osd.$i
	step c osd crush set-device-class "$([ $((i % 2)) = 0 ] && echo ssd || echo hdd)" osd.$i
done
c osd tree --format json | jq -e '[.nodes[]|select(.type=="osd" and .crush_weight==1)]|length==6' > /dev/null || die "OSDs are not in the CRUSH tree"
step c balancer off
step c osd set-require-min-compat-client "$release" --yes-i-really-mean-it

# Pools: replicated, legacy seed, EC and, where available, optimized EC.
step c osd pool create rep 8 8 replicated
step c osd pool create legacy 8 8 replicated
step c osd pool set legacy hashpspool false --yes-i-really-mean-it
step c osd crush rule create-replicated ssdrule default host ssd
step c osd pool create ssd 8 8 replicated ssdrule --size 2
step c osd erasure-code-profile set ec21 k=2 m=1 crush-failure-domain=host
step c osd pool create ec 8 8 erasure ec21
step c osd erasure-code-profile set ec42 k=4 m=2 crush-failure-domain=osd
step c osd pool create ecopt 8 8 erasure ec42
step c osd pool set ecopt allow_ec_overwrites true
step c osd pool set ecopt allow_ec_optimizations true
step c osd erasure-code-profile set msr k=2 m=2 crush-failure-domain=host crush-num-failure-domains=2 crush-osds-per-failure-domain=2
step c osd pool create msr 8 8 erasure msr
step c osd pool create doomed 4 4 replicated
settle
id() { c osd pool ls detail --format json | jq -r ".[]|select(.pool_name==\"$1\")|.pool_id"; }
rep=$(id rep) ec=$(id ec) ecopt=$(id ecopt)

# Pool metadata, flags and snapshots.
step c osd pool application enable rep rbd
step c osd pool set rep nodelete true
step c osd pool set rep nodelete false
step c osd pool set-quota rep max_objects 1000
step c osd pool set rep min_size 2
step c osd pool set rep compression_mode aggressive
step c osd pool mksnap rep snap1
step c osd pool mksnap rep snap2
step c osd pool rmsnap rep snap1
step c osd pool rename legacy legacy-renamed
step c osd pool set rep size 2
step c osd pool set rep size 3
step c osd pool create cache 4 4 replicated
step c osd tier add rep cache --force-nonempty
step c osd tier cache-mode cache readproxy --yes-i-really-mean-it
step c osd tier set-overlay rep cache
step c osd tier remove-overlay rep
step c osd tier cache-mode cache none --yes-i-really-mean-it
step c osd tier remove rep cache
step c osd pool delete doomed doomed --yes-i-really-really-mean-it
step c osd erasure-code-profile set unused k=2 m=1
step c osd erasure-code-profile rm unused

# Cluster and OSD flags.
for f in noout nodown pause norebalance; do step c osd set $f; done
for f in noout nodown pause norebalance; do step c osd unset $f; done
step c osd set-group noup,noout osd.1 h2
step c osd unset-group noup,noout osd.1 h2
step c osd set-nearfull-ratio 0.8

# PG count growth and shrinking. The MGR applies the later steps.
step c osd pool set rep pg_num 13
settle 20
step c osd pool set rep pgp_num 13
settle 20
step c osd pool set ssd pg_num 6
settle 30

# Weights and affinity.
step c osd reweight 1 0.5
step c osd primary-affinity 0 0
step c osd primary-affinity 2 0.5
step c osd primary-affinity 0 1
settle

# Upmap overrides of every kind.
up() { c pg map "$1" --format json | jq -r '.up[]'; }
upmap() {
	local pg=$1 set other
	set=$(up "$pg" | tr '\n' ' ')
	for other in 0 1 2 3 4 5; do case " $set" in *" $other "*) ;; *) break ;; esac; done
	echo "$set|$other"
}
IFS='|' read -r set other <<< "$(upmap "$rep.1")"
first=${set%% *}
# A replacement must keep one replica per host, so use the neighbour OSD.
step c osd pg-upmap-items "$rep.1" "$first" $((first ^ 1))
IFS='|' read -r set other <<< "$(upmap "$rep.2")"
# shellcheck disable=SC2086
step c osd pg-upmap "$rep.2" $(echo $set | tr ' ' '\n' | tac | tr '\n' ' ')
IFS='|' read -r set other <<< "$(upmap "$rep.3")"
step c osd pg-upmap-primary "$rep.3" "$(echo "$set" | awk '{print $2}')"
IFS='|' read -r set other <<< "$(upmap "$ec.1")"
first=${set%% *}
step c osd pg-upmap-items "$ec.1" "$first" $((first ^ 1))
settle

# Temporary mappings. OSDs clear them after peering, so they are short lived.
# shellcheck disable=SC2086
temp() { step c osd pg-temp "$1" $2; }
temp "$rep.4" "$(up "$rep.4" | tac | tr '\n' ' ')"
step c osd primary-temp "$rep.5" "$(up "$rep.5" | tail -1)"
temp "$ec.2" "$(up "$ec.2" | tr '\n' ' ')"
temp "$ecopt.2" "$(up "$ecopt.2" | tr '\n' ' ')"
step c osd primary-temp "$ecopt.3" "$(up "$ecopt.3" | sed -n 5p)"
step c osd rm-primary-temp "$ecopt.3"
step c osd pg-temp "$rep.4"
settle

# Blocklist.
step c osd blocklist add 127.0.0.1:0/12345 3600
step c osd blocklist range add 127.0.1.0/24 3600
step c osd blocklist rm 127.0.0.1:0/12345

# CRUSH weight sets (choose_args), weights and hierarchy.
step c osd crush weight-set create-compat
step c osd crush weight-set reweight-compat osd.0 0.7
step c osd crush weight-set create rep positional
step c osd crush weight-set reweight rep osd.2 0.5 0.8 1.1
step c osd crush reweight osd.3 2.0
step c osd crush weight-set rm rep
step c osd crush weight-set rm-compat
step c osd crush tunables hammer
step c osd crush tunables optimal
settle

# Older bucket algorithms through an edited map.
legacycrush() {
	c osd getcrushmap -o /tmp/cr.bin && crushtool -d /tmp/cr.bin -o /tmp/cr.txt &&
		awk '/^host h0 /{a="list"} /^host h1 /{a="tree"} /^host h2 /{a="straw"} /^rack r0 /{a="straw"} /^(root|rack r1) /{a=""} a!=""&&/alg straw2/{sub("straw2",a)} {print}' /tmp/cr.txt > /tmp/cr2.txt &&
		crushtool -c /tmp/cr2.txt -o /tmp/cr2.bin && c osd setcrushmap -i /tmp/cr2.bin
}
step c osd set-require-min-compat-client "$release" --yes-i-really-mean-it
step legacycrush
settle

# OSD down, out, back in, removal and a replacement with a higher ID.
step stoposd 2
step c osd down 2
step c osd out 2
settle 15
step c osd lost 2 --yes-i-really-mean-it
step startosd 2 --pid-file /var/run/ceph/osd.2.pid
step c osd in 2
settle
# The stock MON exits when a new OSD registers its device class while the
# edited map is in place, so restore the straw2 map before adding one.
restorecrush() { c osd setcrushmap -i /tmp/cr.bin; }
step restorecrush
settle
step c osd out 1
step stoposd 1
step c osd down 1
settle 15
step c osd crush remove osd.1
step c osd rm 1
step newosd 6
step c osd crush set osd.6 1.5 host=h0
step c osd new 00000000-0000-4000-8000-000000000109 7
step c osd setmaxosd 10
step c osd purge 7 --yes-i-really-mean-it
settle
step c osd pool delete ssd ssd --yes-i-really-really-mean-it
end=$(epoch)

for e in $(seq 1 "$end"); do
	c osd getmap "$e" -o "$work/full/$e.bin" > /dev/null 2>&1 || echo "full $e: not available" >> "$out/checks.txt"
done
for i in 0 2 3 4 5 6; do stoposd $i; done
kill "$(cat /var/run/ceph/mgr.x.pid)"
kill "$(cat /var/run/ceph/mon.a.pid)"
while kill -0 "$(cat /var/run/ceph/mon.a.pid 2>/dev/null)" 2>/dev/null; do sleep 0.2; done
sleep 1

same=0 osdinc=0
prev=
for e in $(seq 1 "$end"); do
	ceph-kvstore-tool rocksdb /d/mon/store.db get osdmap "$e" out "$work/inc/$e.bin" > /dev/null 2>&1 ||
		echo "inc $e: not in the MON store" >> "$out/checks.txt"
	f=$work/full/$e.bin
	[ -s "$f" ] || continue
	if ceph-kvstore-tool rocksdb /d/mon/store.db get osdmap "full_$e" out /tmp/full > /dev/null 2>&1; then
		cmp -s /tmp/full "$f" && same=$((same + 1)) || echo "full $e: getmap differs from the MON store" >> "$out/checks.txt"
	fi
	# Mounting the OSD store is slow, so sample it.
	if [ $((e % 10)) = 0 ] && timeout 30 ceph-objectstore-tool --no-mon-config --data-path /d/osd.0 --op get-inc-osdmap --epoch "$e" --file /tmp/inc > /dev/null 2>&1; then
		cmp -s /tmp/inc "$work/inc/$e.bin" && osdinc=$((osdinc + 1)) || echo "inc $e: osd.0 differs from the MON store" >> "$out/checks.txt"
	fi
	cp "$f" /tmp/m
	osdmaptool /tmp/m --dump json 2>/dev/null > "$work/dump/$e.json"
	osdmaptool /tmp/m --test-map-pgs-dump-all 2>/dev/null | grep ' raw (' > "$work/pgs/$e.txt"
	ceph-dencoder type OSDMap::Incremental import "$work/inc/$e.bin" decode dump_json > "$work/incdump/$e.json" ||
		echo "inc $e: ceph-dencoder failed" >> "$out/checks.txt"
	osdmaptool /tmp/m --export-crush /tmp/crush > /dev/null 2>&1
	crushtool -i /tmp/crush --dump > "$work/crush/$e.json"
	if [ -n "$prev" ] && cmp -s "$work/crush/$e.json" "$work/crush/$prev.json"; then rm "$work/crush/$e.json"; else prev=$e; fi
done
echo "epochs $end: $same full maps equal to the MON store, $osdinc sampled incrementals equal to osd.0" >> "$out/checks.txt"
tar -C "$work" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -cf - full inc dump incdump crush pgs | gzip -9n > "$out/vectors.tar.gz"
ls -l "$out" >&2
