# Cross-repo behavioral corpus

Shared fixture corpus for the cross-repo plugin equivalence behavioral check.

Each `*.json` file is a fixture run through the deterministic plan gates
(`CompletenessGate`, `DesignCoverageGate`) in `weft-local` and any sibling
plugin that implements the same gates. The canonicalized finding lists must
match.

A sibling plugin's test reads a SYMLINK or COPY of this directory. When
updating fixtures, mirror the change in the sibling plugin's matching
testdata directory.

Schema: see `corpus.go` (FixtureFile struct).

## Fixture catalog

| File | Shape | Exercises |
|---|---|---|
| `01_trivial.json` | 1 task, fully spec'd | clean baseline (no findings) |
| `02_typical.json` | 5 tasks, simple linear deps | normal happy-path plan |
| `03_high_fan_out.json` | 4 tasks, 3 dependents → 1 foundation | `checkHighDependencyCount` LOW finding |
| `04_missing_acceptance.json` | 3 tasks, two missing AC | `checkTaskDefinition` HIGH findings |
| `05_circular_dep.json` | 3 tasks in a cycle | `detectCycles` CRITICAL finding |
| `06_no_wiring.json` | 4 fully specified tasks, no integration role or dependency edges | Completeness and design coverage emit no findings. |
| `07_complex_mixed.json` | 12 tasks, mixed states, some missing description | combined paths |

When a plugin's cap-emitting `Check` aggregator is the comparison surface,
synthetic findings exceeding the advisory cap surface a HIGH cap finding. The
weft-side harness applies the same cap so the canonical outputs stay in sync.
