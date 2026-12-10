# D2 worker-path correctness capstone

One `TestD2Capstone` uses the selected assembled host and its matching bundled
provider. Item 3 reuses the landed attestation fixture with current/stale ephemeral roots
outside the review allowlist and a replacement inode at the attested pathname.
The public audit distinguishes normal verdicts from lease_root_mismatch refusal.

Items 1/3/5/6 execute real worker runs; 4/7 check worker admission; 8 checks the
hermetic guarded-pi classifier and disabled executable. Item 2 is explicitly
`not_worker_path`: the host has no MCP workflows tool, so the probe talks to its
actual materialized provider over the shared stdio transport. The real docs
malformed-evidence refusal is non-discriminating for bridge-wrap removal; the
existing `TestWorkflowsTransitionBridgesStructuredGateError` owns that proof.
Flat public dispatch still supplies no gate contract; see `TestAFCapstone` and
`docs/architecture/runner-runtime-verdict-audit-proof.md`. No flat probe is added.

Publication observations cover configured Git refs and checked command entry
points, with same-fixture positive controls. The malicious engine pushes its
own newly created commit to a disposable filesystem remote. This is not proof
of general API interception or sandbox prevention. No live pi or network is used.

## Manual release-base measurement

Build the base and its staged plugin together from a temporary source archive,
with private build HOME and explicit source/linker attribution. Never execute
that host with operator HOME. Select it through absolute WEFT_CAPSTONE_BINARY
for every scenario, including item 2's materialization.

`record_evidence.py --base --output-dir <owned-evidence> -- <isolation-wrapper-go-test-command>`
retains Go JSON, stderr, the command rc and per-item/arm classifications. Crashes,
signals, missing terminals and launch failures produce descriptive incomplete
measurement records; they are not counted as regression proof. `--input` plus
`--recorded-exit-code` can summarize an already retained raw run without rerunning
it. This collector is manual and never part of make check.

Base `ab2022979`: 1/2 non-discriminating; 3/4/5/6/7 red at the intended public
boundaries; 8 not applicable to the host (repository tool absent at base).
The base can be re-measured with the manual procedure above.
