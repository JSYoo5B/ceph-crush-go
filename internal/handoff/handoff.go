// Package handoff connects osdmap to a constructor of placement that is not
// part of the public API. placement.NewCluster copies its input because the
// caller may change it. A snapshot never changes its data, so osdmap hands it
// over without a copy.
//
//benchmark:none holds one function value; the osdmap benchmarks cover its use
package handoff

// NewCluster has the type
//
//	func(prev *placement.Cluster, s placement.Spec) (*placement.Cluster, error)
//
// It validates like placement.NewCluster but keeps the slices and maps of s,
// which nobody may modify afterwards. A non-nil prev supplies derived data
// for the parts of s that it already holds. The result does not refer to
// prev. Package placement sets the variable during initialization.
var NewCluster any
