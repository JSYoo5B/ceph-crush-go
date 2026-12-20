// Package placement maps Ceph objects to placement groups and OSDs.
//
// NewCluster takes the decoded placement data for one OSDMap epoch,
// including a validated CRUSH map. The returned Cluster is immutable and
// safe for concurrent use. Build another Cluster for a new epoch.
//
// Cluster.ObjectToPG resolves the object's locator and name. Cluster.Map
// returns the raw, up and acting sets for that PG. Temporary overrides
// can change the acting primary even when the acting and up sets agree.
// Cluster.ActingPGs scans the pools for PGs served by one OSD.
//
// A missing pool returns ErrNoPool. A seed outside the pool's PG count
// returns ErrPGOutOfRange. Input errors wrap crush.ErrInvalidInput or
// crush.ErrUnsupported.
package placement
