// Package osdmap turns the binary OSDMaps of a Ceph cluster into immutable
// snapshots that compute placement.
//
// Decode reads a full map. Snapshot.Apply reads the incremental update that
// leads to the next epoch and returns another snapshot. The caller passes the
// cluster and epoch it received with the bytes, and the library compares them
// with the content. Use Inspect to read that identity from a stored map.
//
// A Snapshot answers every question for one epoch. Placement computes the PG,
// OSDs and shard of an object. Pool, OSD and Flags return the stored values
// that a client needs to address a request. Selecting an address or read
// target, choosing the current snapshot, fetching missing epochs and
// resending requests belong to the caller. Check Pool.MissingMergeAndResend
// before using the pending PG count or resend epochs from a client map.
//
// # Checks
//
// Both encodings carry a CRC over their own bytes, which is always verified.
// An incremental also carries the CRC of the full map it leads to. Checking
// that value needs a byte-identical encoding of the whole new map, including
// data that only OSDs use. This package has no encoder and does not perform
// that check. A caller that needs it can fetch the full map of the same epoch.
//
// # Refused input
//
// ErrStale means that the snapshot already covers the update and the caller
// can ignore it. ErrGap means that earlier epochs or a full map are needed.
// ErrWrongMap reports another cluster or epoch, ErrCorrupt reports damaged
// bytes and crush.ErrUnsupported reports an encoding or feature this library
// does not support. A failed call returns no snapshot and leaves the existing
// one unchanged.
//
// # Ownership
//
// The package keeps no reference to input bytes. Snapshots are safe for
// concurrent use, also while Apply runs on them. The caller owns returned
// slices and maps.
package osdmap
