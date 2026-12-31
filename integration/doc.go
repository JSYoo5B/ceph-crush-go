// Package integration compares Go placement with the pinned Ceph releases.
//
// These tests replay stored stock output without Docker. The variable in
// parentheses selects a freshly generated directory instead.
//
//   - TestV1Vectors runs the crushtool mappings under testdata/v1, and
//     TestDecodeCRUSH decodes the binary maps beside them (CEPH_CRUSH_V1_DIR).
//   - TestUnusualMaps covers maps that the CRUSH compiler refuses to write
//     (CEPH_CRUSH_UNUSUAL_DIR).
//   - TestOSDMapVectors decodes recorded full maps, applies the incrementals
//     and compares placement (CEPH_CRUSH_OSDMAP_DIR).
//
// On a Linux Docker host, CEPH_CRUSH_NATIVE=1 enables the live tests.
// CEPH_TEST_IMAGE selects the Ceph image and thereby the release. Without it,
// they use the pinned Tentacle image of releases.json.
// TestLiveCRUSH exercises MON-built maps. TestLivePlacement compares
// controlled map changes with stock tools, the MON and the client.
// TestLiveObserved checks daemon reports at their reported epochs.
// TestLiveMapDelivery and TestLiveClientMapDelivery compare maps received
// through ceph-msgr-go or check the expected release or encoding refusal.
package integration
