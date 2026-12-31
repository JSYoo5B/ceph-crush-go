# Contributing

Start with the behaviour you want to change and the smallest input that
shows it. Check the [placement contract](SPEC.md) before changing a public
type or the order of a calculation.

## Finding the code

- For a refused binary map, start at `osdmap.Decode`, `Snapshot.Apply` or
  `DecodeCRUSH`. The error names the section and the
  [outcome table](SPEC.md#binary-maps-and-updates) its meaning.
- For a wrong value after an update, compare the snapshot from `Apply` with
  `Decode` of the full map of the same epoch. If they differ, follow
  `readUpdate` and `state.update`. If they agree, check the decoder.
- For a rejected CRUSH map, start at `crush.NewMap`. Bucket validation
  checks the hierarchy and stored arrays. Rule validation checks the steps,
  and `crush.Map.Execute` returns its refusal. An accepted rule may still
  fail for a specific input.
- For a different device selection, follow `Map.Execute` into classic or
  MSR selection. Check the bucket draw and the supplied weights before
  changing retry logic.
- For a misplaced object, compare `Cluster.ObjectToPG` first. If the PG
  agrees, follow `Cluster.Map` from raw through up to acting. The first
  differing set narrows the search to rule execution, overrides or
  temporary placement. Compare both the primary and its shard.
- For a native mismatch, check the map epoch and the inputs in
  `integration/convert` first. The live tests describe the cluster changes.
  The librados, MON and osdmaptool comparisons each handle their own output.

## Local checks

Use Go 1.25 for the product and Go 1.26 for the separate fixture module.
From the project root, run the following without Docker.

```sh
bash tools/check_policy.sh
bash tools/check_benchmarks_test.sh
bash tools/check_benchmarks.sh
bash tools/native_matrix_test.sh
gofmt -l .
go build -mod=readonly ./...
go vet -mod=readonly ./...
go test -mod=readonly -count=1 ./...
go test -mod=readonly -race -count=1 ./...
go -C integration build ./...
go -C integration vet ./...
go -C integration test -count=1 ./...
```

Formatting should list no files. The fixture tests replay stored
`crushtool` and OSDMap vectors and check input conversion. Live tests skip by default.
[CI](.github/workflows/ci.yml) also runs bounded fuzzing and vulnerability
checks. All of these checks must pass before merge.

## Checking compatibility

For product changes, run the affected comparisons for each supported pin
before merge. Documentation-only edits are exempt from native comparisons.
The [native workflow](.github/workflows/native.yml) runs them for every
pinned release when code changes, and once a week. Each version has its own
jobs: `tools` records new vectors with the stock tools and replays them, and
the others compare live clusters. The run summary lists skipped tests, which
leave coverage open.

Start it by hand to choose versions. A version that is not pinned uses the
official tag, for example to try a patch version before pinning it:

```sh
gh workflow run native.yml -f versions='reef squid 20.2.6'
```

Compatibility evidence comes only from the official `quay.io/ceph/ceph` images,
pinned by digest in [releases.json](integration/releases.json). This covers
live comparisons and recorded vectors. Do not cite a result from a rebuilt or
reduced image, such as the default image of ceph-testcontainers-go.

To reproduce a live comparison, choose the image on a Linux Docker host. The
tests read the release from the running cluster and default to the pinned
Tentacle image.

```sh
CEPH_CRUSH_NATIVE=1 CEPH_TEST_IMAGE=quay.io/ceph/ceph:v19.2.7 \
  go -C integration test -count=1 -timeout 110m -run '^TestLive' -v .
```

Choose the stock answer that can expose the change.

| Change | What to compare |
| --- | --- |
| CRUSH selection | Replay `crushtool` mappings across algorithms, rule steps and types, profiles, choose_args, replica counts and input ranges. Include MON-built maps. |
| Object or PG placement | Check `osdmaptool --test-map-object` and [every PG](integration/testdata/osdmap/pgs.sh) against the same exported map. |
| Changes between epochs | Check the MON and librados at a stable epoch. During recovery and splits, use the epoch reported by each PG. |
| Erasure coding | Repeat placement and epoch checks for EC and MSR pools. Check holes, primaries and the client's primary shard, including optimized EC where available. |

Build inputs from stock dumps. Read only missing bucket data and removed
OSD weights from binary maps. Cross-check bucket IDs, algorithms, items and
weights, epoch, max_osd, existence and existing OSD weights against the
dumps. Check any new field before relying on it. Expected answers must
come from Ceph independently of the Go implementation.

To support another release, compare the [reference sources](SPEC.md#reference-sources),
add its image and features to `releases.json`, update the source pins and
repeat all comparisons. The tests and the workflow need no other list.
Keep the representative vectors with their inputs, image and
[generator](integration/testdata/v1/gen.sh). Use a separate output directory
for wide runs. Check differences before replacing any stored expectation.

The [unusual maps](integration/testdata/unusual/gen.sh) record what stock does
with rules and tunables that the CRUSH compiler refuses.
`TestUnusualMaps` states which of them the library refuses.

The [OSDMap vectors](integration/testdata/osdmap/gen.sh) record every epoch of
one scripted cluster per release: full map, incremental, stock dump and
`osdmaptool` placement. The [upgrade vectors](integration/testdata/osdmap/upgrade.sh)
hold selected epochs of clusters whose daemons move to a later release one by
one. `TestOSDMapVectors` replays both without Docker. Set
`CEPH_CRUSH_OSDMAP_DIR` to replay another recording.

## Measuring performance

Benchmarks sit beside the code in `bench_test.go` and need only the product
module. The input sizes are documented there. Compare two commits with the
same benchmarks on an idle machine:

```sh
bash tools/bench_compare.sh -b '^BenchmarkExecute$' BASE HEAD ./crush
```

The script leaves the working tree alone, alternates the commits for ten
rounds and prints the output directory. Install
[benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat) to get a
comparison with confidence intervals. When you report a result, include
`environment.txt`, the hardware and the sample count, and check
the load averages first. Timings do not gate CI.

To find the cause of a cost, profile one package:

```sh
bash tools/bench_profile.sh ./placement '^BenchmarkMap$/large/plain'
```

| Question | Where to look in the output directory |
| --- | --- |
| CPU hotspots | `go tool pprof -top bench.test cpu.out` |
| Allocation sites | `go tool pprof -sample_index=alloc_space -top bench.test mem.out` |
| Retained memory | `go tool pprof -sample_index=inuse_space -top bench.test mem.out`. The profile is written after the run, so it shows only what is still referenced. |
| Contention | `mutex.out` and `block.out`, from a parallel benchmark. The test framework's own waiting also appears in `block.out`. |
| GC frequency and cost | `gc.txt`, one [gctrace](https://pkg.go.dev/runtime#hdr-Environment_Variables) line per collection |

`bash tools/check_benchmarks.sh` reports a product package without a benchmark.
If a package has no meaningful workload, put `//benchmark:none <reason>` on
its own line at the end of the package comment in `doc.go`.

## Writing a change

Keep the README focused on using the library. Put preconditions, ownership
and errors on the exported Go symbol. Explain non-obvious behaviour near
the code or test that depends on it. Update the specification when the
contract changes. Check links and compile examples after moving them.

Read the output of `go doc -all` for each affected package and `go doc`
for the changed symbol. Check paragraph breaks and list indentation.
Use plain names in field and grouped constant comments because the CLI
prints those comments verbatim.

Summarize observable changes and verification in the commit or pull request.
Keep development history in version control. Follow the
[source and publication rules](AGENTS.md#source-provenance).
