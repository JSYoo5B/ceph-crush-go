# ceph-crush-go

Compute Ceph object placement in Go from the maps a cluster publishes.
Give the library a binary OSDMap and it returns the PG, OSDs, shard and
addresses for an object. It needs Go 1.25 or later and uses only the standard
library. It opens no connections and runs no Ceph tools.

This module is pre-release, and its API can still change.

## Find where an object lives

Decode a full map once and reuse the snapshot, also from several goroutines.
`Inspect` reads the cluster and epoch from a file saved by
`ceph osd getmap`. A client passes the values it received with the map
instead.

```go
// Error handling omitted for brevity.
id, err := osdmap.Inspect(data)
snapshot, err := osdmap.Decode(data, id)

pool, ok := snapshot.PoolByName("images")
pg, err := snapshot.Placement().ObjectToPG(placement.Locator{Pool: pool.ID}, "obj")
mapping, err := snapshot.Placement().Map(pg)
primary, ok := snapshot.OSD(mapping.ActingPrimary) // primary.Addrs
```

`mapping.Acting` and `mapping.ActingPrimary` are the OSDs serving the PG at
that epoch. During recovery they can differ from `mapping.Up` and
`mapping.UpPrimary`. Without a usable OSD, `ActingPrimary` is
`placement.NoOSD`. For erasure-coded pools, `mapping.PrimaryShard` is the
shard addressed through the acting primary.

For an object request, `Cluster.ObjectToPGWithHash` returns both the PG and
the full 32-bit hash. The PG seed alone cannot recover that hash.

Each named snapshot in `pool.Snaps` includes its ID, name and UTC creation
time (`CreatedAt`). Use `CreatedAt.Unix()` if you need whole seconds.

## Follow map changes

`Apply` takes the incremental for the next epoch and returns a new snapshot.
The old one stays valid for requests already in progress.

```go
next, err := snapshot.Apply(data, id)
```

An update the snapshot already covers returns `osdmap.ErrStale`, and one
after a missing epoch returns `osdmap.ErrGap`. The
[outcome table](SPEC.md#binary-maps-and-updates) covers the other errors.
The [examples](osdmap/example_test.go) compare two stored epochs and follow an
object through an update.

## Supported clusters

Decoding and placement match stock output for every recorded epoch of
Quincy v17.2.8, Reef v18.2.7, Squid v19.2.7, Tentacle v20.2.4 and Umbrella
v21.2.1 clusters. Upgrade comparisons start at Squid. See
[Ceph compatibility](SPEC.md#ceph-compatibility) for the details and limits.

A client built on this library still has to:

- Receive maps, fetch missing epochs and decide which snapshot is current.
- Check which fields the MON sends. The [tested ceph-msgr-go version](integration/go.mod)
  receives maps suitable for replicated and ordinary EC placement on all
  five releases. Check `Pool.MissingMergeAndResend` before relying on merge
  or resend information. For optimized EC, use a map that includes the
  [non-primary shards](SPEC.md#delivery-through-ceph-msgr-go).
- Choose an address and read target, pause, send and resend requests.

## Other starting points

- Compute placement from values you decoded yourself with
  `placement.NewCluster`. Keep stored bucket data and the weights of removed
  OSDs, because rebuilding them from a JSON dump can change placement.
- Run a CRUSH rule directly with `crush.Map.Execute`.
- Find the PGs an OSD serves with `placement.Cluster.ActingPGs`.
  This scans every PG in every pool.
- Read the [placement contract](SPEC.md) or the [contributing guide](CONTRIBUTING.md).
  See [third-party notices](THIRD_PARTY_NOTICES.md) for the straw2 tables.
