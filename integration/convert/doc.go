// Package convert builds native comparison inputs from stock Ceph dumps.
//
// The fixture supplements JSON with stored bucket data from the CRUSH map
// and removed OSD weights from the OSDMap. It checks overlapping fields
// against the dumps. Squid lacks Tentacle's nonprimary_shards pool field.
//
// These readers belong to the fixture. Product callers supply decoded values.
package convert
