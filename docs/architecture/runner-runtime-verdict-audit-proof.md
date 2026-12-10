# RunnerRuntime verdict audit proof

## Scope and existing implementation

The aggregate-verdict amendment in [ADR 0012](../adr/0012-runner-runtime-unavailable-policy.md)
already specifies the production behavior shipped by commit `9d6ec0211`:
one acknowledged passed/rejected row per nonempty attempted flat gate set,
before history, metrics, checkpoint, rerun or disposition. This verification
adds composed public readback coverage without another recording path or a new
record shape. Missing/refused/uncertain recording remains
`GateEvaluationRecoveryError`. Empty rosters produce no verdict row.

`TestRunnerRuntimeVerdictsPublicRead` admits an explicitly test/embedder-supplied
flat contract through the existing queue and worker lease fixture. It runs the
actual RunnerRuntime, forwards its generated records through the real plugin
worker recorder, and reads committed records through `tasks list_gate_evaluations`
with one-row pagination. Its rejected-then-passed, passing-only and empty-roster
arms assert count, joined name, task/engine/model, UUID/receipt identity, phases,
attempts, outcomes and rejection evidence. Repeated reads and a different task
check stability and isolation. The lease has no workflow and emits no workflow
state entries.

This is runtime/recorder/reader composition, not proof that public flat dispatch
supplies nonempty gate contracts. The AF capstone's empty-contract sentinel
remains unchanged. Local readback does not establish remote omega ingestion.

`TestRunnerRuntimeVerdictAuditRecovery` also checks that metrics remain empty on
unacknowledged audits across passed/rejected, missing/refused/uncertain/wrapped
delivery, managed/legacy workspace and existing/no-checkpoint cases. The
aggregate success test supplies the positive metrics control.

## Mutation observations

Observed on 2026-10-24 UTC using Go 1.24.4 with automatic toolchain upgrades
enabled. The source was copied from base `2cea1c2d569ed501fbfa2e9501448b369906c6db`
plus the accompanying tests into a private temporary snapshot. Each mutation
matched exactly once, changed source bytes, compiled, failed an expected test
assertion, and was restored byte-for-byte. Every restored command returned 0.
The tests did not mutate the checkout.

Commands used `go test -count=1 -p 1 -parallel 1 -v`, followed by:

- Public readback: `./plugins/weft-local/pluginserver -run '^TestRunnerRuntimeVerdictsPublicRead$'`.
- Recovery/empty-roster: `./core/executor -run '^TestRunnerRuntime(VerdictAuditRecovery|EmptyRosterSkipsVerdictAudit)$'`.

| Mutation | Command | Mutant rc | Observed assertion | Restored rc |
| --- | --- | --- | --- | --- |
| Bypass runtime verdict recording call | Public readback | 1 | Public rows 0, want 2 (and 0, want 1) | 0 |
| Blank verdict Model | Public readback | 1 | Public attribution mismatch with empty Model | 0 |
| Blank verdict Engine | Public readback | 1 | Public attribution mismatch with empty Engine | 0 |
| Suppress only rejected audit | Public readback | 1 | Public rows 1, want 2 | 0 |
| Swallow verdict persistence errors | Recovery/empty-roster | 1 | Want GateEvaluationRecoveryError, got nil | 0 |
| Replace aggregate name with first member | Public readback | 1 | Public attribution mismatch with GateName=first | 0 |
| Remove empty-roster exception | Recovery/empty-roster | 1 | Empty roster recorded an audit or failed normal completion | 0 |

Both snapshot baseline commands returned 0. Compile errors were not counted as
proof.

The final repository-wide gate is a separate observation on the exact committed
revision. Mutation results alone do not assert `make check` success.
