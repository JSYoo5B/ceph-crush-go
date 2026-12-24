// Package bucketdata derives the list sums, tree nodes and straw lengths that
// stock Ceph stores for a bucket built in one step. Tests and the integration
// module use it to build maps without a stored binary.
//
// It is not public because a bucket from an existing map can store other
// values, and replacing them can change placement. Decode those instead.
//
//benchmark:none only tests and fixtures build buckets this way
package bucketdata
