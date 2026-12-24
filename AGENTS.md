# Agent instructions

Read [CONTRIBUTING.md](CONTRIBUTING.md) before making changes.
Use [SPEC.md](SPEC.md) for the placement contract and release boundaries.

## Product boundary

- Keep the product module on the standard library alone, without cgo,
  native libraries, subprocesses or I/O. Put anything that needs Ceph tools,
  containers or ceph-testcontainers-go in the `integration` module.
- Refuse inputs whose placement is unsupported or undefined. Do not
  estimate a result or claim support without a stock comparison.

## Source provenance

- Determine behaviour, encodings and constants from the pinned Ceph sources,
  the CRUSH paper and stock tool, daemon and client output. Do not consult
  other implementations, including the Linux client and language ports.
- Write Go independently. Do not copy comments, transliterate C or C++,
  mirror upstream function boundaries or reuse identifiers beyond names
  required by an encoding or documented tool output.
- Record the tag, commit, source paths and license. Describe behaviour as
  "determined from" the source and results as "verified against" named
  evidence. Identify the independent Go implementation.
- The only copied interoperability data allowed are the two straw2 tables
  in `crush/ln_tables.go`. Preserve the provenance and rationale there,
  [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), the license and the
  tests that pin every entry.

## Keeping changes maintainable

- Group code by responsibility. Keep the main path readable in execution
  order and isolate tool-specific parsing from test scenarios. Split files
  when the reasons to change them differ. Metrics only guide inspection.
- Write for a Go developer who has no access to previous conversations.
  Explain decisions and surprising consequences where they matter.
  Keep each public contract in Go doc and each package overview in doc.go.
- Update the existing explanation when behaviour changes. Turn a useful
  discovery into a regression test or a short constraint near the affected
  code. Keep run transcripts, experiment diaries, task lists and generated
  summaries out of the tree. Preserve reproducible vector inputs and
  expected results needed by tests.
- The module is pre-release. Change a public API directly and update its
  callers, tests and docs together. Do not add compatibility wrappers or
  deprecated aliases.
- In the change description, summarize the effect, why it matters, what
  ran and any remaining limits. Remove temporary files after use.
  Do not add a changelog.

## Verification

- Follow the [contributor checks](CONTRIBUTING.md#local-checks). Run native
  comparisons on an authorized Linux Docker host.
- Match each claim to the commit, release and configuration tested. Unit
  tests, stored vectors and live comparisons are separate evidence. Never
  count skipped tests as passes.
- When a failure returns after a fix, or a defect appears while its test
  passes, first confirm that the test fails for that defect.

## Publication

- Use English for repository content and GitHub communication. Omit upstream
  PR, issue and tracker links. Cite a tracker as plain text, for example
  `Ceph Tracker 82652`.
- Review source, fixtures, docs and outgoing text for private paths, accounts,
  hostnames, addresses, domains, remote-access helpers, logs and secrets.
  Use repository-relative paths. Keep software and hardware details only
  when relevant to reproducibility or performance.
- Build binaries outside the tree. Stage by path and inspect the staged diff
  and its statistics for binaries and build outputs. Merge the base branch
  instead of rebasing. Never force-push.
- Set an area label and issue type (Bug for suspected or confirmed defects,
  Feature for capabilities, Task for maintenance or research). Use closing
  keywords only for completed issues whose blockers are all closed.
  Otherwise use `Refs` or `Part of`.
