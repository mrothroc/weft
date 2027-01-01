# The unit test passes. The export is missing a column.

> Design, build and document a CSV export for orders in multiple currencies.

That was the only request. The animation condenses a single local Weft OSS
run. Scripts stood in for Claude Code, Codex and Pi. Weft ran the workflow
and the bundled `weft-local` plugin executed the repository’s checks.

## What happened

1. **Claude Code designed the export.** It wrote three required columns to
   `design.csv` — `id`, `total` and `currency`.
2. **Codex reported “Done. CSV export is ready.”** The Go unit test passed.
   It checked that 1,250 cents prints as `12.50`. The export still had only
   two columns.
3. **Weft blocked the handoff to Pi.** The next command in the verification
   gate, `sh check-columns.sh`, compared the header from `go run .` with
   `design.csv`. The script exited with status 1.

   ```text
   Expected id,total,currency, got id,total
   missing currency
   ```

4. **Codex revised the export.** Weft sent the finding back to Codex, which
   added the missing column. Weft reran both checks and both passed.
5. **Pi wrote the docs.** Weft started the documentation stage automatically.
   Pi ran the corrected export and put the result in `example.md`.

   ```csv
   id,total,currency
   42,12.50,USD
   ```

## Change the agent, keep the check

The `execution.engine` setting chooses who does the work. The gate on
`implement → document` requires both commands to succeed before documentation
can start. Swap the implementation engine and the same gate still applies.

Here’s the demo’s `.weft/process.yaml`. The engine names refer to configured
executors. The demo supplied model settings separately and kept
`check-columns.sh` in the example repository.

```yaml
process: {name: gate-demo}
initial: design
states:
  - name: design
    executor_action: design
    execution: {engine: claude}
  - name: implement
    executor_action: implement
    execution: {engine: codex}
  - name: document
    executor_action: execute
    execution: {engine: pi}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: design, to: [implement]}
  - {from: implement, to: [document]}
  - {from: document, to: [done]}
gate_bindings:
  - {transition: {from: implement, to: document}, gate: verification, auto: true}
gates: {verification: {}}
verification:
  commands:
    - [go, test, ./...]
    - [sh, check-columns.sh]
```

See [per-stage execution settings](../architecture/stage-execution-settings.md)
for engine and model configuration. For a hands-on exercise that deliberately
fails a build and retries, run `weft docs get --topic first-workflow`.
