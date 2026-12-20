# ceph-crush-go

Compute Ceph object placement in Go from a decoded OSDMap and CRUSH map.
The library needs Go 1.25 or later and uses only the standard library.
It opens no connections and runs no Ceph tools.

This module is pre-release. See [Ceph compatibility](SPEC.md#ceph-compatibility)
for the supported versions and limits.

## Find the OSDs for an object

Build a snapshot from one map epoch. Pass the decoded CRUSH rules and
buckets in a `crush.Spec` and the pool, OSD and override data in a
`placement.Spec`. The caller owns map decoding and updates.

```go
// Error handling omitted for brevity.
var cm *crush.Map
cm, err = crush.NewMap(rules)
snapshot.CRUSH = cm

var cluster *placement.Cluster
cluster, err = placement.NewCluster(snapshot)

var pg placement.PG
pg, err = cluster.ObjectToPG(placement.Locator{Pool: 3, Namespace: "images"}, "obj")

var mapping placement.Mapping
mapping, err = cluster.Map(pg)
```

Use `mapping.Acting` and `mapping.ActingPrimary` for the OSDs serving the PG
at `mapping.Epoch`. During recovery they can differ from `mapping.Up` and
`mapping.UpPrimary`. For erasure-coded pools, `mapping.PrimaryShard` gives
the shard addressed through the acting primary.

Reuse the snapshot across concurrent lookups. Build a new cluster value
when the map changes. Preserve stored bucket data and removed OSD weights
during decoding. Reconstructing them from a JSON dump can change placement.

## Other starting points

- Run a CRUSH rule directly with `crush.Map.Execute`.
- Find the PGs an OSD serves with `placement.Cluster.ActingPGs`.
  This scans every PG in every pool.
- Read the [placement contract](SPEC.md) or the [contributing guide](CONTRIBUTING.md).
  See [third-party notices](THIRD_PARTY_NOTICES.md) for the straw2 tables.
