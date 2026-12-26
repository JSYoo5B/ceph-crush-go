// Package convert builds native comparison inputs from stock Ceph dumps.
//
// The fixture supplements JSON with stored bucket data from the CRUSH map
// and removed OSD weights from the OSDMap. It checks overlapping fields
// against the dumps. Reef omits MSR tunables. Reef and Squid both omit
// Tentacle's nonprimary_shards pool field.
//
// Package osdmap is the product decoder. These readers stay separate from it so
// that a decoding error cannot hide by affecting both sides of a comparison.
package convert
