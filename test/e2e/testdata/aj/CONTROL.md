# AJ capstone — positive control on the merge-base (819ef99b)


> As-built update: The captured gated_pipeline diagnostic below is preserved verbatim as historical evidence. That scheduler mode and its local executor have since been removed; the current scheduler submits to a worker through Service.

## Method (one run controls every arm)

```text
git archive 819ef99b | tar -x -C <mb>
mkdir -p <mb>/test/e2e/testdata/aj
cp test/e2e/aj_capstone*.go <mb>/test/e2e/
cp test/e2e/testdata/aj/*.json test/e2e/testdata/aj/README.md <mb>/test/e2e/testdata/aj/
cd <mb> && make build
WEFT_CAPSTONE_BINARY=<mb>/weft go test ./test/e2e -count=1 -p 1 -parallel 1 -run TestAJCapstone -v
```

The test SOURCE is copied in as well as the binary, because arms 07 and 11 read files
from the tree — an arm that read the HEAD tree while running the merge-base binary
would be measuring two revisions at once.

## Result: 11/11 arms FAIL, each naming its own boundary

(Long diagnostic lines are elided with `…` for readability; the file:line, task id and
boundary name are never elided.)

```text
aj_capstone_test.go:253: AJ capstone covers 12 release tasks (11 arms derived from release 1000000000000001)
aj_capstone_worker_test.go:109: AJ arm01 task 1000000000000003: design score = 57.5, want 39.2857142857143 (the merge-base formula scores this fixture 57.5 by awarding weight t …
aj_capstone_worker_test.go:120: AJ arm01 task 1000000000000003: evaluated = <nil>, want true (a partial judgement is still a judgement)
aj_capstone_worker_test.go:124: AJ arm01 task 1000000000000003: response has no `unevaluated` list (merge-base shape); keys=[design_id disposition findings mode plugin_source p …
aj_capstone_test.go:265: AJ verdict 01_1000000000000003 kind=B pass=false
aj_capstone_test.go:265: AJ verdict 02_1000000000000004 kind=R pass=false
aj_capstone_test.go:430: AJ arm03 task 1000000000000005: install --check-assets output does not carry INDEX_ABSENT
aj_capstone_test.go:433: AJ arm03 task 1000000000000005: install --check-assets still prints NOT_INSTALLED (the merged token AJ split)
aj_capstone_test.go:444: AJ arm03 task 1000000000000005: plugin check output does not carry PLUGIN_ABSENT
aj_capstone_test.go:447: AJ arm03 task 1000000000000005: plugin check still prints NOT_INSTALLED (the merged token AJ split)
aj_capstone_test.go:455: AJ arm03 task 1000000000000005: install token=INDEX_ABSENT exit=3; plugin token=PLUGIN_ABSENT exit=3
aj_capstone_test.go:265: AJ verdict 03_1000000000000005 kind=B pass=false
aj_capstone_test.go:488: AJ arm04 task 1000000000000006: no scope line with all five fields
aj_capstone_test.go:265: AJ verdict 04_1000000000000006 kind=R pass=false
aj_capstone_test.go:553: AJ arm05 task 1000000000000007: daemon_freshness has no currency_scope key; keys=[assessment_scope binary_modtime binary_path cache_ttl_seconds  …
aj_capstone_test.go:265: AJ verdict 05_1000000000000007 kind=R pass=false
aj_capstone_worker_test.go:317: AJ arm06 task 1000000000000008: gate_evaluation rows 1 -> 1 across the resumed run (resumed run settled "blocked") — the reopened claim is a res …
aj_capstone_worker_test.go:327: AJ arm06 task 1000000000000008: resumed run settled "blocked", want escalated (task_queue rows=b2f43aa0-d319-448e-af02-fa50b10ea361:leased, cedb …
aj_capstone_worker_test.go:330: AJ arm06 task 1000000000000008: gate_evaluation rows 1 -> 1 across redispatch+resume (settled "blocked")
aj_capstone_test.go:265: AJ verdict 06_1000000000000008 kind=B pass=false
aj_capstone_source_test.go:267: AJ arm07 task 1000000000000009: <mb>/core/go.mod does not require github.com/googl …
aj_capstone_source_test.go:274: AJ arm07 task 1000000000000009: <mb>/core/go.mod has no `github.com/google/uuid v… …
aj_capstone_source_test.go:283: AJ arm07 task 1000000000000009: GOWORK=off go build ./... failed in core/ (exit 1) — core is not module-self-contained
aj_capstone_test.go:265: AJ verdict 07_1000000000000009 kind=B pass=false
aj_capstone_test.go:617: AJ arm08 task 1000000000000010: *scheduler.LocalTaskSource does not declare RecordGateEvaluation; the gated_pipeline path cannot record a dispos …
aj_capstone_test.go:265: AJ verdict 08_1000000000000010 kind=B pass=false
aj_capstone_worker_test.go:364: AJ arm09 task 1000000000000011: escalated queue row status = "leased"; an escalation must release the lease
aj_capstone_worker_test.go:367: AJ arm09 task 1000000000000011: task_queue rows=f19a531b-cac8-4059-8beb-adccaa50f201:leased
aj_capstone_test.go:265: AJ verdict 09_1000000000000011 kind=B pass=false
aj_capstone_worker_test.go:423: AJ arm10 task 1000000000000012: redispatch refused on the ORIGINAL MCP session (started before daemon.db existed); tool error text="redispatch u …
aj_capstone_test.go:265: AJ verdict 10_1000000000000012 kind=B pass=false
aj_capstone_source_test.go:472: AJ arm11 task 1000000000000013: unjustified bare `sql.Open(` at test/e2e/dogfood_canary_test.go:277 — use openCapstoneDB so readers inherit PRAG …
aj_capstone_source_test.go:472: AJ arm11 task 1000000000000013: unjustified bare `sql.Open(` at test/e2e/foreign_db_boot_test.go:24 — use openCapstoneDB so readers inherit PRAG …
aj_capstone_source_test.go:472: AJ arm11 task 1000000000000013: unjustified bare `sql.Open(` at test/e2e/local_worker_test.go:193 — use openCapstoneDB so readers inherit PRAGMA …
aj_capstone_source_test.go:472: AJ arm11 task 1000000000000013: unjustified bare `sql.Open(` at test/e2e/quest_sdlc_isolation_e2e_test.go:31 — use openCapstoneDB so readers inh …
aj_capstone_source_test.go:486: AJ arm11 task 1000000000000013: justified site test/e2e/foreign_db_boot_test.go:30 is no longer present — the allowlist is stale and now excuses …
aj_capstone_source_test.go:486: AJ arm11 task 1000000000000013: justified site test/e2e/quest_sdlc_isolation_e2e_test.go:36 is no longer present — the allowlist is stale and no …
aj_capstone_source_test.go:502: AJ arm11 task 1000000000000013: 6 bare sql.Open sites across 79 files: 2 justified, 4 unjustified, 2 allowlist entries stale
aj_capstone_test.go:265: AJ verdict 11_1000000000000013 kind=B pass=false
aj_capstone_test.go:203: AJ total wall-clock including fixture cleanup: 49.453s
```

## Arm 06 was initially confounded — and how it was separated

The first version of arm 06 redispatched on `env.mcp`, the ORIGINAL MCP session that
`newLocalWorkerEnv` starts before `.weft/daemon.db` exists. On the merge-base that call
is refused by a *different* AJ defect:

```text
aj_capstone_worker_test.go:260 (FIRST version, since replaced): AJ arm06 task 1000000000000008: redispatch refused: redispatch unavailable: escalation provider not configured
```

That refusal belongs to task 1000000000000012 (arm 10's boot-time `os.Stat` gate), so
arm 06 was failing for arm 10's reason and never reaching the boundary it exists to pin —
the `gate_evaluation` delta. A control that fails *before* the assertion under test cannot
discriminate the fix it claims to cover; the same "red for the wrong reason" pattern this
release has had to pay for before.

The fix is a FRESH MCP session for arm 06's redispatch, started after the first escalation
has already created `daemon.db`. Both tree states can then redispatch, and the only thing
left to differ is the audit delta. Arm 10 deliberately keeps the original-session path,
because that cold session *is* its defect. The two arms now isolate two fixes instead of
both reporting one:

- arm 06 fails on the merge-base at `gate_evaluation rows 1 -> 1 … owner mismatch` — its own
  boundary. The resumed run ends `blocked` precisely because the ownership-gated audit write
  was refused, and that settled status is reported alongside the count rather than fataled
  first, so the delta line is the one that fires.
- arm 10 still fails at the redispatch refusal, which is the boundary it pins.

The reasoning is worth more than the result: when two landing fixes touch one code path,
the control for the later one must route around the earlier one, or a single regression will
look like two and neither arm will be attributable.
