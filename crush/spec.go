package crush

// ItemID identifies a CRUSH item. Buckets have negative IDs and devices have
// non-negative IDs. The bucket with ID b is stored at bucket index -1-b.
type ItemID int32

// None is the CRUSH "none" item. Rules in indep mode place it in a position
// they could not fill, and the position is kept.
const None ItemID = 0x7fffffff

// undefinedItem marks a position not yet decided during execution. It never
// appears in a result.
const undefinedItem ItemID = 0x7ffffffe

// Algorithm is the item selection algorithm of a bucket. The values are those
// of the CRUSH map encoding.
type Algorithm uint8

// Algorithm values follow the CRUSH encoding. See Bucket for the data
// required by each algorithm.
const (
	Uniform Algorithm = 1
	List    Algorithm = 2
	Tree    Algorithm = 3
	Straw   Algorithm = 4
	Straw2  Algorithm = 5
)

// HashKind selects the hash function of a bucket. The pinned release defines
// only RJenkins1.
type HashKind uint8

// RJenkins1 is the Robert Jenkins based hash, the only CRUSH hash function.
const RJenkins1 HashKind = 0

// Bucket describes the children of a negative bucket ID in map order.
// Items and Weights must have the same length. Each weight is a 16.16
// fixed-point value. Type must be positive and Hash must be RJenkins1.
//
// Supply the extra data for the selected algorithm and leave the other
// arrays empty.
//
//   - Uniform requires equal item weights.
//   - List requires one inclusive running sum per item in ListSums.
//   - Tree requires TreeNodeWeights in node order. Item i occupies leaf
//     2*i+1. An empty tree has no nodes. Otherwise the node count must be
//     a power of two from 2 through 128 with room for every leaf.
//   - Straw requires one stored straw length per item in StrawValues.
//   - Straw2 uses the item weights unless a ChooseArg replaces them.
//
// NewMap checks the array shapes and uses the stored values as given.
// Recomputing them can change placement for class shadow trees or straw
// buckets created under an earlier StrawCalcVersion.
type Bucket struct {
	ID        ItemID
	Type      uint16 // > 0; device items have type 0
	Algorithm Algorithm
	Hash      HashKind
	Items     []ItemID
	Weights   []uint32

	ListSums        []uint32
	TreeNodeWeights []uint32
	StrawValues     []uint32
}

// RuleID identifies a rule. Rule IDs are non-negative.
type RuleID int32

// RuleType is the type of a rule. The values are those of the CRUSH map
// encoding.
type RuleType uint8

// Replicated and Erasure use classic steps. MSRFirstN and MSRIndep use
// multi-step retry (MSR) rules. MSRFirstN packs successful selections
// together. MSRIndep preserves unfilled positions as None.
const (
	Replicated RuleType = 1
	Erasure    RuleType = 3
	MSRFirstN  RuleType = 4
	MSRIndep   RuleType = 5
)

// Op is a rule step operation. The values are those of the CRUSH map
// encoding.
type Op uint32

// Take starts a selection and Emit appends it to the result. ChooseLeaf
// selects a device beneath each chosen item. FirstN compacts successful
// selections while Indep preserves positions. Set operations apply to
// subsequent steps in the same execution.
const (
	OpNoop                        Op = 0
	OpTake                        Op = 1 // Arg1: item to start from
	OpChooseFirstN                Op = 2 // Arg1: count, Arg2: type
	OpChooseIndep                 Op = 3 // Arg1: count, Arg2: type
	OpEmit                        Op = 4
	OpChooseLeafFirstN            Op = 6 // Arg1: count, Arg2: type
	OpChooseLeafIndep             Op = 7 // Arg1: count, Arg2: type
	OpSetChooseTries              Op = 8
	OpSetChooseLeafTries          Op = 9
	OpSetChooseLocalTries         Op = 10
	OpSetChooseLocalFallbackTries Op = 11
	OpSetChooseLeafVaryR          Op = 12
	OpSetChooseLeafStable         Op = 13
	OpSetMSRDescents              Op = 14
	OpSetMSRCollisionTries        Op = 15
	OpChooseMSR                   Op = 16 // Arg1: count, Arg2: type
)

// Step is one instruction in a Rule. OpTake takes an item ID in Arg1. In a
// classic rule a take of an item that does not exist has no effect, as in
// stock Ceph.
// A setting uses Arg1 for its value. Choose steps use Arg1 for the count
// and Arg2 for the target type, with zero identifying devices.
//
// A zero count requests the result size passed to Map.Execute. Classic
// choose and chooseleaf steps add negative counts to that size and skip
// the selection if the sum is non-positive. OpChooseMSR rejects negative
// counts and counts above MaxResultSize.
type Step struct {
	Op   Op
	Arg1 int32
	Arg2 int32
}

// Rule identifies an ordered sequence of steps by a unique non-negative ID.
//
// An MSR rule may start with descent and collision limits. Each block
// takes a bucket, selects one or more levels with OpChooseMSR, then emits.
// Only the final selection in each block targets devices.
type Rule struct {
	ID    RuleID
	Type  RuleType
	Steps []Step
}

// Tunables holds the map-wide settings as stored. Supply the values from
// the map even when they match a named Ceph profile. No defaults are filled in.
//
// ChooseTotalTries counts retries after the first attempt.
// A positive OpSetChooseTries value sets the total number of attempts.
// Retry counts are limited to MaxTries and ChooseLeafVaryR to 32.
//
// StrawCalcVersion names the derivation used for new straw buckets.
// AllowedBucketAlgs records permitted algorithm bits. Neither setting
// changes selection in an existing bucket, so NewMap accepts any value.
type Tunables struct {
	ChooseLocalTries         uint32
	ChooseLocalFallbackTries uint32
	ChooseTotalTries         uint32
	ChooseLeafDescendOnce    uint32
	ChooseLeafVaryR          uint8
	ChooseLeafStable         uint8
	StrawCalcVersion         uint8
	AllowedBucketAlgs        uint32 // bit 1<<a set for each allowed Algorithm a
	MSRDescents              uint32
	MSRCollisionTries        uint32
}

// ChooseArgSet supplies straw2 overrides for one index, usually a pool ID.
// Indexes must be unique within a Spec. Map.Execute uses index -1 only
// when the requested set is absent. Each bucket may occur once per set.
type ChooseArgSet struct {
	Index   int64
	Buckets []ChooseArg
}

// ChooseArg overrides a bucket's straw2 draw. Other bucket algorithms
// validate the array lengths but ignore the overrides.
//
// IDs supplies one hash input per item without changing the returned
// item IDs. WeightSets supplies one 16.16 weight per item for each
// zero-based draw position. Later positions reuse the last vector.
// Indep uses the same base position for all slots in a descent.
// Leave either slice empty to retain that part of the bucket's data.
type ChooseArg struct {
	Bucket     ItemID
	IDs        []ItemID
	WeightSets [][]uint32
}

// Spec describes the decoded inputs to NewMap. The caller may reuse
// all slices after NewMap returns.
//
// MaxDevices is the exclusive upper bound for device IDs in buckets.
// It must be in [0, 0x7ffffffe).
// Bucket IDs range from -1048576 to -1. Bucket and rule IDs must be
// unique within their respective collections. Bucket order is immaterial,
// but item order inside each bucket affects selection.
type Spec struct {
	MaxDevices int32
	Buckets    []Bucket
	Rules      []Rule
	Tunables   Tunables
	ChooseArgs []ChooseArgSet
}
