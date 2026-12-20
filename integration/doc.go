// Package integration compares Go placement with the pinned Ceph releases.
//
// TestV1Vectors replays stored crushtool output without Docker. Set
// CEPH_CRUSH_V1_DIR to replay a freshly generated vector directory.
//
// On a Linux Docker host, CEPH_CRUSH_NATIVE=1 enables the live tests.
// CEPH_CRUSH_RELEASE selects tentacle (default), squid or umbrella.
// TestLiveCRUSH exercises MON-built maps. TestLivePlacement compares
// controlled map changes with stock tools, the MON and the client.
// TestLiveObserved checks daemon reports at their reported epochs.
package integration
