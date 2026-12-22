# Checking an older core reader

Run `make check-wire-compat` from the root. Both `make check` and
`make check-full` include it. After normal workspace setup, prime a cold
module cache once with `GOWORK=off go -C tools/wirecompat mod download`.
Hosted CI does this under `WEFT_CHECK_PUBLISHED_MODULES=1`. The comparison
runs offline and fails if dependencies are missing.

The standalone test links the previous published core with `GOWORK=off`.
It runs `testdata/current.go` by filename from the root with the checkout's
workspace enabled. The producer marshals fresh typed values and checks them
with the current decoders. Only JSON crosses between the builds.

- `plugin.json` exercises the published package manifest reader with the optional
  pool options capability beside an existing daemon declaration.
- `TaskAdhocCommand` exercises the public command decoder with a managed pass.
- `worker_gate_evaluation` exercises `DecodeParams` on the bound request.
  The host owns the envelope, so the reader composes the old public binding
  and audit record and checks task identity and acknowledgements.
- `result.Result` exercises the old strict schema for a review response.
  Catalog extensions and historical host-only validation are outside this test.

Update the producer when a change starts populating an optional field.
The check covers emitted fields in these examples. It cannot establish that
a particular installed provider is compatible.

## Reviewing an intentional break

Prefer preserving the wire contract. If a coordinated upgrade is necessary,
include the exact rejection in the wire change's PR and add one entry per
affected case to the `breaks` array in [breaks.json](breaks.json). For example,
a new audit member appearing on both paths would need both entries below.

```json
[
  {
    "decoder_core": "v0.3.20",
    "record": "TaskAdhocCommand",
    "path": "$.gate.audit_source",
    "rule": "unknown_field",
    "reason": "Record the source of a managed gate verdict",
    "upgrade": "Rebuild ad hoc providers with the new core before host rollout"
  },
  {
    "decoder_core": "v0.3.20",
    "record": "worker_gate_evaluation",
    "path": "$.record.audit_source",
    "rule": "unknown_field",
    "reason": "Record the source of a managed gate verdict",
    "upgrade": "Rebuild pool providers with the new core before host rollout"
  }
]
```

The reviewer verifies the reason and peer rollout plan, removes each entry
in turn to reproduce the named failure, then checks that the reviewed set
passes. A declared break means that reader needs upgrading. Never use it
as evidence of compatibility.

Only exact unknown object members with simple dot-separated identifiers
are eligible. The test reports each refusal, removes just that member from
a private copy and runs the full decoder again. Other refusals, duplicate
entries and unused entries fail. No production payload changes.

## Advancing the baseline

When the root core requirement changes, verify the preceding published
release against the previous release's manifest and sums. Pin that release
in this module, set `current_core` in `breaks.json` to the new root requirement,
run `GOWORK=off go -C tools/wirecompat mod tidy` and review the sums. Remove
retired exceptions and re-review any remaining refusals against the new
reader. Commit the baseline update with the version bump. Keep this module
out of `go.work` and keep its dependency free of replacements.
