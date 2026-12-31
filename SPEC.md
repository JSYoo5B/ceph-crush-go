# Placement contract and verification

## Scope

For a supported input, return the stock Ceph result bit for bit. Refuse an
invalid, unsupported or undefined computation explicitly. Never estimate
placement.

| Component | Responsibility |
| --- | --- |
| `crush` | Validate a decoded CRUSH map and execute a rule for one input. |
| `placement` | Validate a cluster snapshot and compute object, PG and OSD placement at that epoch. Depends on `crush`. |
| `osdmap` | Decode binary full, incremental and CRUSH maps, verify their CRCs and produce an immutable snapshot per epoch. Depends on `placement` and `crush`. |
| Consumer (objecter layer) | Subscribe to maps, fetch missing epochs, choose the current snapshot, select addresses and read targets, pause and resend requests. |
| ceph-msgr-go | Deliver opaque maps with their cluster identity and epoch and send requests to caller-selected targets. |
| `integration` | Convert stock output and compare with native answers in a separate test module. |

The library answers what can be reproduced from stored input alone. A
decision that needs connection state, request history or operator intent
belongs to the consumer. Callers can use `crush` and `placement` with values
they decoded themselves.

The product is a Go 1.25 module with standard library dependencies only.
It performs no I/O, calls no native libraries or subprocesses and keeps no
mutable global state or background workers. The two peer projects declare
and test Ceph constants independently against the pinned source. Neither
imports the other or a shared vocabulary module. Only the Go 1.26 fixture
module uses ceph-testcontainers-go.

Balancer decisions, CRUSH editing, map encoding and precomputed PG tables
are out of scope. Applying an existing upmap is part of placement.

## Inputs, ownership and errors

- `crush.NewMap` and `placement.NewCluster` validate references, ranges and
  structure. They copy retained mutable inputs. A cluster can share an
  immutable CRUSH map. The caller supplies values from a consistent epoch.
- Validated values are safe for concurrent reads. Executions use per-call
  scratch space. Returned slices belong to the caller. Computation must
  terminate without panicking, including when a particular rule input
  requires a runtime refusal.
- `*crush.InputError` identifies the field and reason and wraps
  `crush.ErrInvalidInput` for inconsistent inputs or `crush.ErrUnsupported`
  for unsupported features, execution limits or undefined results.
  Lookups report `placement.ErrNoPool` or `placement.ErrPGOutOfRange`.
- [CRUSH types](crush/spec.go) and [placement types](placement/spec.go)
  define units, IDs and field layouts. Preserve 16.16 weights, including
  in-weights of removed OSDs. Interpret class shadow IDs as bucket IDs.
  Names and class labels stay with the consumer.

## Binary maps and updates

`osdmap.Decode` reads a full map and `Snapshot.Apply` the incremental that
leads to the next epoch. The caller supplies the cluster identity and epoch
it received with the bytes. Each snapshot has one placement view, so
placement and request metadata always come from the same epoch.

| Outcome | Meaning | Possible response |
| --- | --- | --- |
| `ErrStale` | The snapshot covers the epoch. | Ignore the update. |
| `ErrGap` | An earlier epoch is missing. | Fetch it or a full map. |
| `ErrWrongMap` | The cluster differs, or the content is not the announced epoch. | Investigate the source. |
| `ErrCorrupt` | The bytes are truncated, inconsistent or fail the CRC. | Fetch the map again. |
| `crush.ErrUnsupported` | The library does not support an encoding, feature or size. | Stop using this map. |
| `crush.ErrInvalidInput` | Intact bytes describe a map that placement cannot use. | Stop using this map. |

- `Apply` checks the announced identity against the snapshot before it reads
  any data. A failure returns no snapshot. The previous one stays usable.
- The library keeps no reference to input bytes. Returned slices and maps
  belong to the caller. Snapshots can share unchanged internal data.
- The CRC of each encoding covers all of its other bytes and is always
  verified. It detects damage and does not authenticate the sender.
- An incremental also stores the CRC of the resulting full map. Verifying it
  requires re-encoding the complete map, including OSD-only data. Encoding is
  out of scope, so this check is not performed. Tests compare the result with
  the stock full map of the same epoch instead.
- Ceph separates client data from OSD-only data in both encodings. The
  library decodes the client data. From the OSD-only data it reads the
  required OSD release, which determines some cluster flags.
- The supported layouts are envelope 8, full map client data 9 and 10,
  incremental client data 8 and 9, OSD data 9 to 12 and pools 14 or 29
  to 33. A MON chooses the encoding from the features its peer negotiated.
  [Pool version 14](#delivery-through-ceph-msgr-go) lacks some request
  metadata and cannot represent optimized EC placement.
  Fields appended by a newer version that remains
  readable are ignored in OSDMap structures and refused after a CRUSH map,
  where they could change placement.
- Element counts are checked against the remaining input before allocation.
  `osdmap.OSDLimit` bounds the OSD vector, whose size an incremental can set
  without supplying the entries.

| Decoded for | Values |
| --- | --- |
| Placement | CRUSH map; pool type, size, rule, PG counts, object hash and placement flags; OSD existence, up state, in-weight and primary affinity; all PG overrides |
| Addressing requests | OSD client addresses and state bits; cluster and pool flags; required release; pool names, minimum size, stripe width, tiers, snapshots, pending merges and forced resend epochs; EC shard mapping and counts; erasure code profiles |
| Not exposed | Heartbeat and cluster addresses, OSD history and UUIDs, quotas, cache tuning and application tags serve daemons or administration. A blocklisted client learns its state from the OSD's reply. |

Named pool snapshots retain the creation time stored in the map, including
nanoseconds. A fractional part outside 0 through 999,999,999 is corrupt.
The stock JSON dump prints only microseconds.

The [examples](osdmap/example_test.go) show both uses and run with the tests.
`Example_compareEpochs` compares two stored maps without a client.
`ExampleSnapshot_Apply` keeps the current snapshot until an update succeeds
and handles updates that arrive late or early.

## Rule execution

- Execute replicated and erasure rules with take, choose, chooseleaf, emit,
  noop and the applicable retry, vary_r and stable settings. Preserve
  firstn and indep semantics. MSR firstn and MSR indep use their own
  descent, collision retry and choosemsr steps. Keep unfilled indep
  positions as `crush.None`.
- Use the caller's device weights and the selected choose_args weight sets
  and IDs. When the requested index is absent, fall back to index -1,
  then to the bucket's weights and IDs.
- Support uniform, list, tree, straw and straw2 buckets. Use stored running
  sums, node weights and straw values. Never recompute them from item weights,
  which gives the stored values only for buckets built in one step. Changing
  straw_calc_version need not rebuild old buckets, and shadow trees can
  retain different node weights.
- Use both pinned straw2 logarithm tables. Pin every entry in tests and
  verify the first table's rounding and exceptional final entry. The
  [second table](THIRD_PARTY_NOTICES.md) cannot be reconstructed from
  its stated formula without changing placement.
- Keep a map usable when one of its rules is not. A rule with an undefined
  type or step, an unsupported MSR layout or a setting beyond the bounds
  fails when it is executed. The pinned releases ignore undefined steps, and
  run undefined types as classic rules. The library refuses both, because a
  release that defines them would place data differently. As in stock, a take
  of a missing item has no effect in a classic rule. In an MSR rule it
  crashes stock and is refused.
- Ignore undefined `straw_calc_version` values and `allowed_bucket_algs`
  bits. They only affect map editing.
- Enforce [execution bounds](crush/map.go), including `MaxResultSize`
  and `MaxTries`. These are library limits. One execution also has a work
  limit, because the accepted settings multiply. A selection that exceeds it
  returns an error instead of a shorter result. Preserve current map contents
  accepted by the pins, including older tunable profiles, within those limits.

## Placement order

1. Hash the non-empty locator key or else the object name with RJenkins.
   Prefix a non-empty namespace and byte 0x1f before hashing. Reduce by
   pg_num with stable modulo to obtain `PG.Seed`. `ObjectToPGWithHash`
   returns the PG and the hash before this reduction. The API excludes explicit
   locator hashes and refuses the Linux object hash because the pinned
   stock interfaces provide no native comparison for them.
2. Reduce that seed by pgp_num with stable modulo. Combine it with the pool
   ID using the two-input CRUSH hash for HASHPSPOOL or addition otherwise.
3. Run the pool rule for its size with the OSD weights and pool ID as
   choose_args index. Remove nonexistent OSDs to obtain `Raw`. Replicated
   pools compact filtered sets. Erasure-coded pools preserve positions
   with `placement.NoOSD`.
4. Apply pg_upmap, pg_upmap_items and pg_upmap_primaries in order. A full
   override containing an out OSD cancels all three. Skip replacements
   whose destination is out or already present. Swap a selected primary
   into the first position.
5. Filter out down OSDs to obtain `Up`. Select the first available member,
   then apply primary affinity. Only replicated pools move the affinity
   choice to the front.
6. Apply pg_temp and primary_temp to obtain `Acting` and its primary.
   Use the up set when the filtered temporary set is empty. Preserve an
   explicit temporary primary independently. For optimized EC pools,
   accept pg_temp in stored primary-first order and restore shard order.
7. Compute the client's primary shard from the acting primary. For optimized
   EC with pg_temp, search in stored order and translate the position back
   to a shard. Return `NoShard` for replicated pools or no acting primary.

`Cluster.Map` includes the input epoch in each `Mapping`.
`ObjectToPG` and `ActingPGs` return PG identities. Use `Cluster.Epoch` for
their snapshot. `ActingPGs` scans every PG in pool ID and seed order and
propagates the first mapping error.

## Ceph compatibility

### Supported releases

The library supports Quincy through Umbrella. Existing maps can retain
older tunables. Releases before Quincy are outside the scope of this library.

| Family | Reference tag and commit | Effect on placement |
| --- | --- | --- |
| Quincy | v17.2.8 `f817ceb7f187defb1d021d6328fa833eb8e943b3` | Classic rules, full and item upmaps, ordinary EC shard order. |
| Reef | v18.2.7 `6b0e988052ec84cf2d4a54ff9bbbc5e720b621ad` | Classic rules, primary upmaps and ordinary EC shard order. |
| Squid | v19.2.7 `9ec952b9f9668e9fa97e29a4c2b51e951674df2a` | Adds MSR rules. Pools retain ordinary EC shard order. |
| Tentacle | v20.2.4 `7f793731f1b39eb4f465e960113d2363c311b964` | Optimized EC pools can carry non-primary shards. |
| Umbrella | v21.2.1 `ed2469003a67535658f8f38f4c678551e27ad967` | Placement matches Tentacle. Pools can carry a shard mapping and EC shard counts for direct reads. |

A new input or release needs an independent stock comparison before it
can be supported. See [Checking compatibility](CONTRIBUTING.md#checking-compatibility).

### Quincy compatibility

Quincy writes full map client section 9, incremental client section 8 and
pool versions 29 or 30 with Nautilus features and OSD_POOLRESEND. It supports
`pg_upmap` and `pg_upmap_items`. Primary upmaps first appear in Reef.
The pinned Quincy and Reef sources agree on classic CRUSH selection,
pool encoding and object hashing.

The [Quincy recording](integration/testdata/osdmap/quincy) covers 199 full
maps and 198 updates. Each updated snapshot matched its full map. All 6,338
PG mappings matched `osdmaptool`, including 118 with unfilled acting shards
across 18 epochs. The bulk dump can stop at an unfilled shard, so the
recorder and live tests use `--test-map-pg` for each PG on Quincy. The
comparison requires every seed of every pool exactly once.

Live comparisons against the pinned official image covered MON-built
CRUSH rules, placement with overrides, recovery and PG splits. Each PG
report matched the map of its reported epoch. Quincy upgrades remain unverified.

### Reef compatibility

The [reference sources](#reference-sources) show that Reef writes full
client sections 9 or 10, incremental client sections 8 or 9 and pool
versions 29 or 30 with Nautilus features and OSD_POOLRESEND. Reef dumps
omit both MSR tunables. Only classic rules are available.

Classic placement and binary CRUSH decoding were verified against
`crushtool` in the [pinned official image](integration/releases.json).
The [Reef recording](integration/testdata/osdmap/reef) covers 219 full
maps and 218 updates. Placement matched `osdmaptool` and each updated
snapshot matched the full map of the same epoch. Local placement still
requires a usable map from the caller. See [map delivery](#delivery-through-ceph-msgr-go).

### Shard metadata in Umbrella

Pool encoding v33 adds the shard of each erasure code chunk and optional
data and coding shard counts. An Umbrella cluster keeps v32 until
`require_osd_release` reaches Umbrella. The decoder preserves these values
and whether each count is stored. They never change a `Mapping`. Selecting a
direct-read target and handling retries belong to the consumer. Do not
interpret `PrimaryShard` as a direct-read target. Stock JSON dumps omit the
mapping and print an absent count as 0, so tests derive the expected mapping
from the erasure code profile of pools with the `split_reads` flag.

When `require_osd_release` reaches Umbrella, the pinned MON stores shard counts
for existing EC pools but leaves `split_reads` unset and the shard mapping
empty, even if the profile defines one. Both appear when
`allow_ec_optimizations` is set again. Until then an empty mapping does not
show that chunks and shards have the same order.

### Upgraded clusters

Stock daemons may skip one release. Full maps, incrementals and placement were
verified against stock output before, during and after these upgrades of the
pinned releases, with MON, MGR and OSD versions mixed on the way:

| Upgrade | Result |
| --- | --- |
| Squid to Tentacle to Umbrella | 234 full maps and 233 incrementals match |
| Squid to Umbrella | 138 full maps and 137 incrementals match |
| Tentacle to Umbrella | 136 full maps and 135 incrementals match |

The clusters kept bobtail tunables, list, tree and straw buckets, weight sets,
upmap and temporary overrides, and replicated, EC and MSR pools. Upgrades from
a pre-Squid cluster, downgrades and stretch mode remain unverified.

### Delivery through ceph-msgr-go

The [pinned ceph-msgr-go](integration/go.mod) negotiates PGPOOL3 and
OSDENC without OSD_POOLRESEND on client sessions to the MON. The MON
then sends pool version 14. It preserves the placement flags, minimum
size, stripe width, EC profile name and named snapshots. As in Ceph,
the pending PG count defaults to the current count and all three resend
epochs default to zero. `Pool.MissingMergeAndResend` distinguishes these
defaults from stored values.

Version 14 omits the shard mapping, shard counts and set of shards
excluded from primary selection. If a pool has EC optimizations enabled,
`Decode` and `Apply` refuse that encoding with `crush.ErrUnsupported`.
Use a map with pool version 32 or later for optimized EC placement.

[Client delivery](integration/delivery_test.go) was verified against
the MON dump and `osdmaptool` on all five pins for replicated and ordinary
EC pools. The comparisons cover the available pool and OSD state, every
PG, primary addresses and primary shards. After an upmap and a named
snapshot, applying the delivered updates reached the same state as a new
client full map. This comparison covers maps requested from the MON.
An OSD can send a different encoding.

MGR sessions deliver the stored maps on Tentacle and Umbrella, including
optimized EC placement. The pinned Messenger requires Tentacle or later
for this role.

### Reference sources

The Go implementation was written independently. Behaviour was determined
from the pinned LGPL-2.1 sources (some headers also permit LGPL-3.0),
including `src/crush/{crush.h,mapper.c,hash.c,builder.c,crush_ln_table.h,CrushWrapper.cc}`,
`src/common/ceph_hash.cc`, `src/osd/{OSDMap.cc,OSDMap.h,osd_types.cc,osd_types.h}`
and `src/osdc/Objecter.cc`. The single-PG and bulk comparison paths were
determined from `src/tools/osdmaptool.cc`. Binary layouts were also determined from
`src/include/{encoding,denc,utime}.h`, `src/common/bitset_set.h` and
`src/msg/msg_types.{h,cc}`.
