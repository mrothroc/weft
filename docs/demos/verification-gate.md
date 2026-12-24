# A verification gate catches an early “done”

The demo uses a scripted agent and the real verification gate from the bundled
`weft-local` plugin. The replay condenses a single local ad hoc workflow run.

The task was to make `sh health.sh` print `ready`. The workflow ran
`sh check.sh` before allowing the run to advance to its completed state.

| Step | What happened |
| --- | --- |
| Agent returns its first result | “Done. The health command is updated.” The command prints `pending`. |
| Weft runs the check | `sh check.sh` exits 1 with `expected ready, got pending`. Weft records a rejected verification and returns the finding to the agent. |
| Agent revises | “Changed the health check response to ready.” |
| Weft runs the same check again | The verification passes and Weft records `outcome=completed`. |

The check belongs to the repository. This workflow binds it to the transition
out of its working stage:

```yaml
gate_bindings:
  - transition: {from: working, to: checked}
    gate: verification
    auto: true
gates:
  verification: {}
verification:
  commands:
    - [sh, check.sh]
```

For a hands-on exercise that deliberately fails a build and then retries, run
`weft docs get --topic first-workflow`.
