# Placement contract and verification

## Scope

For a supported input, return the stock Ceph result bit for bit. Refuse an
invalid, unsupported or undefined computation explicitly. Never estimate
placement.

| Component | Responsibility |
| --- | --- |
| `crush` | Validate a decoded CRUSH map and execute a rule for one input. |
| `placement` | Validate a cluster snapshot and compute object, PG and OSD placement at that epoch. Depends on `crush`. |
| Consumer (objecter layer) | Decode maps, apply incrementals, verify CRCs, track epochs, select targets and retry requests. |
| ceph-msgr-go | Deliver opaque maps and send requests to caller-selected targets. |
| `integration` | Convert stock output and compare with native answers in a separate test module. |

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
  sums, node weights and straw values. The derivation helpers apply only
  to buckets built in one step. Changing straw_calc_version need not
  rebuild old buckets, and shadow trees can retain different node weights.
- Use both pinned straw2 logarithm tables. Pin every entry in tests and
  verify the first table's rounding and exceptional final entry. The
  [second table](THIRD_PARTY_NOTICES.md) cannot be reconstructed from
  its stated formula without changing placement.
- Enforce [execution bounds](crush/map.go), including `MaxResultSize`
  and `MaxTries`. These are library limits. Preserve current map contents
  accepted by the pins, including older tunable profiles, within those limits.

## Placement order

1. Hash the non-empty locator key or else the object name with RJenkins.
   Prefix a non-empty namespace and byte 0x1f before hashing. Reduce by
   pg_num with stable modulo to obtain `PG.Seed`. The API excludes explicit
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

Squid and Tentacle are the supported families. Existing maps can retain
older tunables. An upgrade from a pre-Squid cluster remains unverified.
Do not add earlier-family support, compatibility wrappers or deprecated aliases.

| Family | Reference tag and commit | Effect on placement |
| --- | --- | --- |
| Squid | v19.2.7 `9ec952b9f9668e9fa97e29a4c2b51e951674df2a` | Pools use ordinary EC shard order. |
| Tentacle | v20.2.4 `7f793731f1b39eb4f465e960113d2363c311b964` | Optimized EC pools can carry non-primary shards. |

Umbrella v21.2.1 (`ed2469003a67535658f8f38f4c678551e27ad967`) is an
optional comparison target. Its CRUSH vectors and live placement checks
match for the cases tested. Pool encoding v33 adds shard mapping and EC
shard counts for direct reads. Selecting a forced read target and handling
retries belong to the consumer. Do not interpret `PrimaryShard` as a
direct-read target.

The Go implementation was written independently. Behaviour was determined
from the pinned LGPL-2.1 sources (some headers also permit LGPL-3.0),
including `src/crush/{crush.h,mapper.c,hash.c,builder.c,crush_ln_table.h,CrushWrapper.cc}`,
`src/common/ceph_hash.cc`, `src/osd/{OSDMap.cc,OSDMap.h,osd_types.cc,osd_types.h}`
and `src/osdc/Objecter.cc`.

A new input or release needs an independent stock comparison before it
can be supported. See [Checking compatibility](CONTRIBUTING.md#checking-compatibility).
