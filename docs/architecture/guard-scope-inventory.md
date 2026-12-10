# Guard scope inventory

What this document is for: a guard's **scope** — the set of items it reaches —
is often a hand-maintained list inside the guard. Such a list can drift from the
tree it is supposed to cover, nothing compares the two, and the guard reports
green while looking at less than its name claims. That is worse than no guard,
because a green result reads as certification.

This sweep found the defect twice independently in one wave, in guards that had
been written to stop hand-maintained facts from rotting. The remedy both
instances established, and the one this document applies, has two halves:

1. **Derive the scope from an authoritative source** (a directory walk, a
   registry, `go.work`, a glob) instead of restating it.
2. **Fail closed on a degenerate enumeration**: zero items means REFUSE, naming
   the cause, not pass. This half is the one most likely to be skipped, and it is
   not optional — deleting a generation or moving a tree otherwise yields a
   vacuous pass.

The [guard proof inventory](guard-proof-inventory.md) records, per guard, whether
something has watched the guard *refuse* (discrimination). This document records
something different and complementary: whether the guard's enumeration is
*right* (coverage). A normal mutation proof shows a guard fires on what it
enumerates; only a coverage test — "a newly added in-scope item is detected" —
shows the enumeration itself.

## The instrument

This inventory was produced by search, not by memory. Commands (run from the
repository root; `-w` because a bare `\bX\b` in a shell pattern is not a word
boundary):

```sh
# Scope-list literals in Go: string slices and maps of paths/dirs/packages.
git grep -nE '\bvar [A-Za-z_]+ *= *\[\]string\{' -- '*.go' 'tools/**' 'internal/**' 'plugins/**'
git grep -nE '(scanRoots|scanDirs|Dirs|Paths|Roots|Packages|Files|allowlist|Allowlist)' -- '*.go'
# Shell arrays and explicit for-lists.
git grep -nE '\b[a-z_]+=\($' -- 'internal/scripts/**' '*.sh'
git grep -nE '\bfor [a-z_]+ in [a-z0-9_./ -]+;' -- 'internal/scripts/**'
# Makefile path-list variables.
git grep -nE '^[A-Z_]+ *:?= *.*(\.md|\.json|\.yaml|\.go|/|\.weft|docs|specs|internal|plugins|core)' -- Makefile
# Allowlist / scope FILES.
git ls-files | grep -iE '(allowlist|scope|scan).*(txt|json|yaml)$'
git grep -nE '\b(find|ls-files|Glob|WalkDir|ReadDir)\b' -- 'tools/**' 'internal/scripts/**'
# Test-implemented guards: scope lists inside *_test.go.
git grep -nE '\bvar [A-Za-z_]+ *= *\[\]string\{' -- '*_test.go'
git grep -nE 'GIT_DIR|t\.Setenv\("GOWORK"' -- '*_test.go' 'internal/**'
```

Positive controls: the search was required to find every *known* instance before
its output was trusted. It found the host-purity pair
(`internal/scripts/lint-core-purity-imports` `host_dirs`, `tools/lint-core-purity/cli_report.go`
`hardGateScanDirs`), `GENERATED_PATHS`, and the emission-sync roots — the last of
which the search revealed is *already* converted (see the exemplar row).

A grep is not this instrument's substitute: a name search conflates a *mention*
with a *proof*, and it cannot tell a scope list from a predicate list. The
non-scope lists the search surfaced (forbidden-import prefix sets, keyword
predicates, token sets, ordering lists) are recorded at the end rather than
tabled, so they are visibly considered and rejected rather than missed.

## Per-entry table

`DERIVED` — already reads an authoritative source (named). `FIXED` — converted
in this sweep. `ACCEPTED` — the list genuinely is the authority, and the code now
says why. `FILED` — a known gap with a measurement and a proposed source,
recorded as its own follow-up. `OWNED BY SIBLING` — a different change already
covers it.

| Location (file:symbol) | What it scopes | Disposition | Note |
|---|---|---|---|
| `internal/scripts/lint-core-purity-imports` `host_dirs` (shell) | host dirs the import guard scans | **FIXED** | Both this list and the Go twin below were replaced by **one shared authority**, `tools/lint-core-purity/host-scan-dirs.txt`. See "The shared authority" below. |
| `tools/lint-core-purity/cli_report.go` `hardGateScanDirs` (Go) | host dirs the AST guard scans | **FIXED** | Reads the same shared file, minus an explicit, named per-guard exclusion (below) — whose removal is filed as "Clean the `internal/cli` core-purity vocabulary findings and drop its AST-gate exclusion". |
| `tools/lint-core-purity/cli_report.go` `astGateExcludedDirs` | dirs the AST gate deliberately excludes from the shared scope | **FILED** | Follow-up "Clean the `internal/cli` core-purity vocabulary findings and drop its AST-gate exclusion": fix or allowlist the six measured findings, then delete the exclusion. Nothing compares the exclusion to the shared scope except `TestAstGateExclusion_IsExplicitAndReasoned`. |
| `internal/scripts/lint-core-purity-imports` `hard_fail_no_exemption_dirs` | dirs where a plugin import is structurally forbidden | **ACCEPTED** | A policy subset, not a tree enumeration; "policy subset" and the Go twin's name are now states in the code. Equality with the Go twin is pinned by `TestPending_HardFailDirs_GoShellParity`. |
| `tools/lint-core-purity/cli_report.go` `hardFailNoExemptionDirs` | as above | **ACCEPTED** | As above. |
| `internal/scripts/lint-core-purity-imports` `force_to_allowlist_plugin_import_dirs` | dirs where plugin imports need an allowlist entry | **ACCEPTED** | Policy, not tree; twin pinned by `TestPending_ForceToAllowlistDirs_GoShellParity`. |
| `tools/lint-core-purity/cli_report.go` `forceToAllowlistPluginImportDirs` | as above | **ACCEPTED** | As above. |
| `tools/lint-core-purity/cli_report.go` `extractionTargetScanDirs` | remaining extraction-target dirs | **FILED** | Needs an extraction-target authority that does not exist yet. |
| `tools/lint-core-purity/cli_report.go` `hostTestReportScanDirs` | `core`, `internal` | **DERIVED** | Coarse tree roots; a new package is already inside them. |
| `internal/scripts/lint-core-purity-imports` `allowlist_files` | allowlist inputs | **DERIVED** | A glob (`testdata/allowlist-internal-*.txt`), not an enumeration. |
| `Makefile` `GENERATED_OUTPUTS.*` and `.weft/doc-generators.yaml` | `verify-generated`'s reach | **DERIVED for regions; ACCEPTED for whole-file registrations** | Updated 2026-10-17: the former `GENERATED_PATHS` row was FILED for dynamic region discovery. Targets now come from the registry owner; explicit whole-file registrations name their producers. Both populations must be nonempty. Unregistered whole-file outputs remain outside scope. |
| `Makefile` `BUNDLED_PATHS` | the two staged-tree paths | **ACCEPTED** | A fixed-shape constant of two paths, not a set that can silently lose a member. |
| `Makefile` `CHECK_IMPL_GATES` | what `make check` runs | **ACCEPTED** | It *is* the authority: each entry is a gate someone owns, not an enumeration of tree contents. |
| `Makefile` `TRANSITIVE_GO_TOOLCHAIN_GATES` | underivable Go-toolchain goal residue | **ACCEPTED** | Already labelled residue (the reachable set is derived from the goal graph). |
| `internal/scripts/file-length-allowlist.txt` | per-file length waivers | **ACCEPTED** | An allowlist of exceptions is the authority; it is reviewed as such. |
| `tools/lint-core-purity/testdata/allowlist-internal-*.txt` | per-package purity waivers | **ACCEPTED** | Policy allowlist, tightened per release by `lint-pending-purity`. |
| `tools/lint-docs-vocab/main.go` `scanRoots` | which trees are vocab-scanned | **ACCEPTED** | `docs/` and `specs/` *are* the policy authority for OSS-doc neutrality (there is no other source that says which trees are public). Now fails closed if either root is missing, so a moved tree cannot yield a vacuous pass. |
| `tools/lintvocab/dated_record.go` `datedRecordPatterns` | the class `lint-docs-vocab`'s accepted paths must belong to (`lint-oss-product-refs` no longer exempts it; dated records are redacted for publication) | **ACCEPTED** | One shared definition of path *patterns* (ADRs, audits, date-prefixed design-history specs), not an enumeration of files; undated specs and design docs are scanned. A test pins the patterns with a reason each, and `lint-docs-vocab` keeps its narrower explicit list. |
| `tools/lint-skill-topics/main.go` `scanRoots` | which skill dirs are scanned | **FIXED** | Replaced by `discoverScanRoots`, which globs `plugins/*/skills` and refuses an empty match. A new skill-bearing plugin was previously invisible. |
| `tools/lint-wire-detail-leak/main.go` `httpTransportDirs` | dirs the wire-leak scan reads | **FILED** | Needs a "wire surface" authority that does not exist. |
| `tools/domain-import-inventory/config.go` `defaultDirs` | informational scan scope | **ACCEPTED** | A stated *default* (fully overridden by `-dirs`) for a target that never exits non-zero, so drift cannot read as green certification. |
| `tools/lint-core-purity/exit_gate.go` `exitGatePackages` | packages carrying exit-gate literals | **FILED** | The conversion is a design question (which packages *should* carry gate literals). |
| `tools/lint-core-purity/gate_family_literals.go` `gateFamilyLiteralPaths` | files with gate-family literals | **FILED** | As above. |
| `tools/lint-core-purity/host_scope_interpretation.go` `hostScopeInterpretationPaths` | files interpreting host scope | **FILED** | As above. |
| `tools/lint-core-purity/status_literals.go` `scopedStatusLiteralPaths` | files with scoped status literals | **FILED** | As above. |
| `plugins/weft-platform/embed_test.go` `expectedSkillIDs` | expected embedded skills | **FILED** | Embed-manifest list; conversion is a manifest-derivation question. |
| `plugins/weft-sdlc/embed_test.go` `expectedSkillIDs`, `expectedCommandIDs` | expected embedded ids | **FILED** | As above. |
| `sdlc-contract/contract_test.go` `expectedNames`, `sdlc-contract/docs_test.go` `expectedDocNames` | contract / doc set | **FILED** | As above. |
| `internal/cli/exit_token_sync_test.go` `outcomeLiteralRoots` | roots the emission walk covers | **DERIVED — exemplar** | A walk *is* the scope, with a fail-closed zero check and a permanent `TestOutcomeLiteralWalkSeesANewFile`. This is the model the sweep applies. |
| `internal/cli/daemon_worker_imports_test.go` `forbiddenWorkerImportPrefixes` | forbidden import prefixes | **ACCEPTED** | A forbidden-prefix predicate, not a scope list. |
| `internal/daemon/workitem_invariants_test.go` `deniedParts` | denied token parts | **ACCEPTED** | Predicate. |
| `internal/app/core_boot_test.go` `strictPackages`, `forbiddenImports` | boot import policy | **ACCEPTED** | Predicate. |
| `internal/app/storage_guard_test.go` | storage import policy | **DERIVED** | Reads the production package set. |
| `plugins/weft-local/schemas/schemas_test.go` `expectedTools` | expected tool ids | **DERIVED** | Asserts against the schema files it reads. |
| `plugins/weft-local/internal/review/severity_lookup_guard_test.go` `guardGeneratedSuffixes` | generated-file suffixes | **ACCEPTED** | A suffix naming convention. |
| `internal/mcp/docs/served_doc_sync_test.go` | served-doc set | **DERIVED** | Asserts against the production served-doc list. |
| `core/process/gate_inventory_test.go`, `internal/plugin/gate_inventory_test.go`, `internal/cli/workflow_inventory_test.go` | inventory completeness | **DERIVED** | Read the registry/catalog, which is the authority. |

## The shared authority for the host-purity pair

Both halves of `lint-core-purity` run from one list,
`tools/lint-core-purity/host-scan-dirs.txt`: one repo-relative directory per
line, blank lines ignored, `#` starting a trailing comment. Before this change
the two halves carried separate copies, and they had already diverged — measured
with the set difference of the two literals:

- present in the Go AST list, absent from the shell list: `internal/freshness`;
- present in the shell list, absent from the Go AST list: `internal/cli`,
  `internal/surface`.

Running the Go guard against the *union* of the two lists surfaces six
pre-existing violations, all in `internal/cli`, all cloud/provider vocabulary
that belongs to a separate cleanup:

```
internal/cli/cloud_image_digest.go: forbidden-comment (cloud-provider vocabulary)
internal/cli/review_envelope.go:   forbidden-field: ActionClass
internal/cli/tenant_resolution.go: forbidden-field: TenantID (x2)
```

Adding `internal/cli` to the AST scan therefore cannot be done here without
turning `lint-core-purity` red, so the AST guard subtracts it through an
**explicit, named** exclusion (`astGateExcludedDirs`) rather than by the two
lists quietly differing. The exclusion is asserted two ways: a test pins that
every excluded directory is still present in the shared file (so it cannot
become invisible to *both* guards), and that it is absent from the AST scope.

Fail-closed: a missing shared file, a file with no directory entries, or a file
whose entries all miss the disk each make **both** guards refuse with exit 2,
naming the cause. The shell guard exits 2 through its `could_not_evaluate`
contract; the Go tool returns 2 directly. (`go run` maps a non-zero exit to
status 1, so the two is observed by running the built binary or by reading the
guard's own message.)

Coverage tests, kept permanently:

- `tools/lint-core-purity/host_scan_scope_test.go`: a host dir added to the shared
  source is walked and a violation planted in it is caught (the coverage arm),
  plus the three fail-closed arms and the exclusion pin.
- `internal/scripts/purity_imports_guard_test.go` arms 15–18: the same shared
  source derives the shell guard's scope; a new dir is scanned, and a missing or
  degenerate scope refuses.

`go-work-modules` is the same remedy applied to a module list: it reads the
`use` block of `go.work` and refuses an empty enumeration, which is why
`check-modules` and `lint` can no longer disagree about what the workspace is.

## What this sweep does NOT establish

This is an inventory of hand-maintained **scopes** — which items a guard reaches.
It says nothing about guards whose **predicate is too narrow**: a guard that
looks at every file but asks the wrong question is a different, unaudited failure
class. Do not read this sweep as a general guard audit.

Two further limits. The list of non-scope literals below is what the search
surfaced, not an exhaustive claim: a guard that is silent on success, or one the
search's patterns did not match, is not tabled here. And a conversion is only as
good as its authoritative source: `derive from the tree` fixes a list that can
lose a member, but says nothing about whether the *tree* is the right scope for
the guard.

## Non-scope lists (considered and rejected)

Predicates, keyword sets, token sets and ordering lists — not scopes, listed so
the distinction is visible: `design/security.go` tokens, `review/score.go` `OrderedSeverities`,
`verification/signatures.go` environment signatures, `executor/adapters.go`
`BuiltinAdapterNames`, `install/installer.go` `SupportedClients`,
`plugin_env*.go` / `secret_env.go` key sets, `plugin/embedded_builtin.go`
`embeddedPluginDirs`, `cli/daemon_worker.go` credential env keys,
`sdlc-contract/*.go` name lists, `lintvocab/sdlc.go` `SDLCEntityNames`,
and `migrations/runner.go` `Steps`.

## Governing records

- [ADR 0017](../adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md):
  a guard whose advertised reach exceeds its actual reach suppresses the fix for
  its own gaps, because the green result is taken as coverage. Documenting the
  actual reach is the mitigation; this inventory is the scope-side instance of it.
- [Guard proof inventory](guard-proof-inventory.md): the complementary
  discrimination-side record.
