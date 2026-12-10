# Foreground engine proof

Build from the revision under proof with the toolchain pinned by `go.work`.
Use the [local toolchain recipe](../../CONTRIBUTING.md#local-toolchain-and-linter-recipe)
to select that version.
Run the live command only on an operator host with real Claude and Codex
credentials and no Weft worker or scheduler. The live command can make
billable model requests.

```sh
make build
proof_dir="$(mktemp -d)"
go build -o "$proof_dir/check-live-foreground" ./tools/check-live-foreground

"$proof_dir/check-live-foreground" preflight \
  --claude-model "$claude_model" --codex-model "$codex_model" --timeout 3m

"$proof_dir/check-live-foreground" live --weft "$PWD/weft" \
  --claude-model "$claude_model" --codex-model "$codex_model" --timeout 3m \
  --evidence "$proof_dir/evidence"
```

Set the two model variables to the model IDs approved for the proof. Preflight
uses bounded metadata and login-status probes and writes JSON to stdout. The
live command repeats preflight before creating scratch state. It skips cells
with unready prerequisites. The Pi and OpenCode rows are always **NOT VERIFIED**
for this procedure, with `cli_absent` when appropriate. A missing required
Claude or Codex pass gives the live command a nonzero exit status.

The evidence directory must be new. It contains preflight, help, served docs
and their provenance, the home-state comparison, per-engine foreground
records, verified patches, and JSON and Markdown matrices. The tool preserves
the scratch repos so the recorded Git references can be inspected independently.
Raw engine and auth output stays out of the evidence files. The tool checks for
workers and schedulers immediately before and after dispatch. Each dispatch has
its own runtime, authority, and bundle cache and uses the real operator home
for credential discovery. The scratch project disables the bundled provider
and discovered user plugins for dispatch. A Claude live run starts the operator's
configured MCP servers, including an installed Weft if configured, under the
real `HOME`.

`home-state.json` classifies changed paths from before/after manifests, ignoring
access time. `auth.json` refreshes and their directory metadata are exempt.
Shared-host maintenance index changes and their directory metadata are
**NOT VERIFIED** because the snapshot cannot attribute those writes. Other
changes fail the home invariant and are listed by path. Engine execution
verdicts are independent. The live command exits nonzero when the home
invariant is incomplete or fails.

### Re-render older evidence offline

Create an observation file with paths relative to `~/.weft` (`.` for the root).
Use `created`, `modified`, or `deleted` for each change. For example:

```json
{
  "observation": "Post-run mtime scan on the shared proof host",
  "changes": [
    {"path": "auth.json", "change": "modified"},
    {"path": "runtime/maintenance/index.json", "change": "modified"}
  ]
}
```

```sh
"$proof_dir/check-live-foreground" matrix --evidence "$existing_evidence" \
  --observed-changes "$observed_changes_json"
```

This rewrites the two matrices and labels the home verdict as coming from the
recorded observation. It neither probes nor runs engines.

## Offline fixture proof

Run from the repo root after staging the bundle with `make build`. Capture
`go test -json` so both outcomes and each mutation's independent witness are
available in the transcript. The tests use private state and fixture executables.

```sh
go test -count=1 ./tools/check-live-foreground
evidence_dir="$(mktemp -d)"
isolated_home="$(mktemp -d)/homes.noindex/foreground"
tools/check-runtime-isolation/run-isolated "$isolated_home" sh -c '
  go test -json -count=1 -p=1 -parallel=1 -timeout=15m \
    -run "^TestCLISingleShotPrompt(WithoutSDLC|SelectionProof|StartAndExitProof|ProcessProof|RuntimeJournalRedirect)$" \
    ./test/e2e/cli_singleshot
  rc=$?
  printf "cli_singleshot rc=%s\n" "$rc"
  exit "$rc"
' >"$evidence_dir/fixture-proof.jsonl" 2>&1
```
