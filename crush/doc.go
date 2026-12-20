// Package crush executes Ceph CRUSH rules over a validated map.
//
// Supply decoded buckets, rules, tunables and choose_args in a Spec.
// NewMap copies and validates the inputs. The returned Map is immutable
// and safe for concurrent use. Map.Execute selects items for a rule,
// input value and device weight vector.
//
// Pass stored bucket data when reading a map. Deriving it from the final
// item weights can change the selected devices for a bucket built in
// stages or under different tunables.
//
// Use errors.Is to distinguish ErrInvalidInput for inconsistent inputs
// from ErrUnsupported for unsupported features or undefined results.
package crush
