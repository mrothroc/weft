# gates — orientation

The SDLC gates. Read this before changing gate logic, design scoring, or debugging a
refused transition.

Full docs:
- [release-deploy-ceremony.md](../../../../sdlc-contract/docs/release-deploy-ceremony.md)
  — the deploy gate: completeness basis, git evidence, target-repo resolution.
  Staged into the binary: after editing it run `make stage-bundled-package` and
  commit the staged copy and `inventory.json`.
- [transition-gate.md](../../../../docs/transition-gate.md) — the transition gate.
- [gate-authoring-surfaces.md](../../../../docs/architecture/gate-authoring-surfaces.md)
  — the three executable surfaces, the catalog and its consumers, `on_unavailable`.
- [verification-pipeline.md](../../../../docs/architecture/verification-pipeline.md)
  — design scoring and its guards.

## What bites

- **`gatecatalog` is the one source** for gate names, evidence help and the script
  contract; `make generate` writes it into `plugin.yaml`, doc regions and help. But a
  new entry also needs a runnable handler and touches hand-written consumers,
  including a string constant in `test/e2e/capstones/ae_capstone_test.go` that no
  reference grep finds. Update it; never delete the pin or loosen it.
- **Manifest `bundle.gates` and `handles_gate_types` are inventory, not callable
  handlers** (ADR 0003). Review aggregate names use underscores, with no separator
  normalization.
- **Design weights live only in `design/dimensions.go`**, a dimension counts only
  when a gate declares it on that run, and every emitted category must be a
  dimension.
- **A dead judge is neither a pass nor a rejection.** Record `outcome=unavailable`
  and the `policy_action` separately; absent `on_unavailable` means escalate.
- **`cancelled` tasks do not block a deploy**; never delete, complete or move one to
  clear the gate.
- **Probe the gate; don't predict it.** A refused transition mutates nothing and
  lists every unmet condition.
- **Untracked files make the tree dirty; a branch behind its upstream is not
  pushed.** The deploy runs CLI-only from inside the target checkout, matched by
  directory name.
- **The running gate is the installed plugin binary**; a merged fix is not
  observable until you reinstall. Never `force=true` past a true positive.
- **The code-review subcheck reads release-scoped evidence**, validated by
  `internal/releasecode` ([AGENTS.md](../releasecode/AGENTS.md)). A weft-local release
  satisfies it with a scoped review at the deploy commit. `allow_skip_code_review=true`,
  with an operator and an audited `bypass_reason`, is an emergency hatch, not the
  normal path.
- To exercise a gate without a task: `weft gate run <name> --evidence …`.
