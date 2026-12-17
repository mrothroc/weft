# Agent Workflow Gates

This topic describes how a reviewed context primer fits into the shipped agent
workflow, **which checks each SDLC plugin actually enforces today**, and which
documented-looking behaviours are NOT enforced. Read it before claiming a task
that requires a context primer, or when a completion gate refuses a task for a
missing or unsatisfied primer.

The topic is **domain-neutral**. The provenance schema described in the
capability section applies to any plugin that opts into the work-session
provenance contract. The SDLC plugin populates primer status values with
vocabulary like "design", but the field NAMES and the abstract model stay the
same regardless of plugin.

## Why the primer comes first

The design (or whatever your plugin's primer kind is) IS your context primer.
Writing it forces you to enumerate constraints, reference artifacts, and the
approach. The review verifies your understanding before you write code.
Implementing against a reviewed primer is reliably different from implementing
against a description — code review cannot catch missing constraints, only the
primer review can.

This is why the same agent should handle both the primer and the
implementation. **Do not split design and implementation across separate
agents**; splitting them loses the context the primer process builds.

If code writing is delegated to a spawned subagent or an external executor
(`codex` through `clink`, `gemini`, or another separate context window), that
delegate is the implementing agent. It must also claim the task, author the
primer, and carry it through review. Calling it a tool does not preserve
authorship continuity; this discipline follows where code is written.

The enforced boundary is **primer before IMPLEMENTATION**, not primer before
the work session. See the next section for why those differ.

Cross-reference: `docs/architecture/verification-pipeline.md` (sections "Design
as Context Primer" and "The Critical Gap") for the underlying principle.

For executor and worker dispatch, see `{{invoke "docs" "get" "topic" "multi-executor"}}`.
Its workflow worker drives design -> design review -> implementation in one
executor. That is this same authorship-continuity rule, not a separate rule for
the worker path.

### Genuine handoff: the sanctioned exception

Authorship continuity has one sanctioned exception: a genuine handoff when the
original design author cannot continue because they crashed, timed out, or were
reassigned. ADR 0001 requires the replacement claimant to record that handoff
as an audited waiver on the claim itself. Supply BOTH
`design_cleared_by` and `design_cleared_reason`; a half-filled pair is invalid.

Make a single claim with the audited waiver:

```
{{invoke "tasks" "claim" "task_id" "\"<id>\"" "agent_id" "\"<new-agent>\"" "design_cleared_by" "\"<who-authorised>\"" "design_cleared_reason" "\"<why the author cannot continue>\""}}
```

The waiver applies to that claim; it is not standing permission to ignore
authorship continuity. Runtime refusal is a separate concern: default
deployments classify and report an unwaived mismatch but admit the claim, while
deployments that opt into authorship enforcement refuse it. A claim that is not
refused does not make an unaudited handoff compliant.

## Shipped workflow order

The canonical `software-engineering` workflow declares the `needs_design` state
**claimable**, with `claim_target: claimed` and `executor_action: design`, and
its prompt template instructs the CLAIMING agent to author the design. In other
words the claimed work session CONTAINS the design work. The shipped order is:

```
1. Move the release to in_progress.
2. Claim (or dispatch) the task — claims are blocked until the
   release is in_progress.
3. The assigned agent authors the primer (SDLC: the design
   document). Do NOT write implementation code yet.
4. Submit the primer for review (SDLC: {{invoke "designs" "review"}}),
   address feedback, and reach APPROVED.
5. The SAME agent implements against the reviewed primer.
6. Verify and complete the task.
7. Code review, then the release deploy gates.
```

Claiming or dispatching may open a work session BEFORE the primer exists. That
is expected and correct: the first work performed in that session is primer
work. Nothing in the shipped product treats it as a violation.

## What is enforced today

Enforcement belongs to the active plugin; this section describes the bundled
weft-local plugin. It never compares a primer's attachment timestamp against a
work-session start timestamp.

### Bundled weft-local plugin

On the stock workflow, redispatch an approved task in `needs_design` or
`ready_for_implementation` ad hoc without changing its status. A new session
implements the stored design through `todo → claimed → in_progress`. A confirmed
ad hoc failure after approval leaves the task ready for that retry. If the
provider refuses the entry before reservation, follow its working entry hint.
For example, a task in `todo` that still requires approval and has no design
must start at `needs_design`.

Claim/begin admission is gated by the prerequisite policy in
`plugins/weft-local/internal/service/prerequisite_policy.go`. The governing
process definition decides whether the current state may begin work and which
primer kinds that state requires: a claimable design state may begin design
work and reports an approved primer as required; a non-claimable design state
is refused at claim time. Store-backed production wiring additionally requires
the task's release to be in progress.

Starting implementation is gated separately: the stock workflow binds the
`approved_design_if_required` precondition to `claimed → in_progress`
(`sdlc-contract/workflows/software-engineering.yaml`, implemented in
`plugins/weft-local/internal/runtimeinit/preconditions.go`). A task that entered
the design path cannot move into implementation without an approved design
review, and an audited design clear does not satisfy it.

Neither check produces a completed-task attachment-ordering verdict.

## What is NOT enforced today

Do not rely on any of the following. Each was previously documented here as a
guarantee and none of it is performed by the shipped product:

- `{{invoke "tasks" "claim"}}` does NOT attach a primer reference to the work session.
  No normal task workflow attaches one.
- Task completion does NOT compare a primer's attachment time with the
  session's start time.
- The `release_shipped` deploy gate does NOT aggregate per-task primer verdicts.
  Its subchecks are in `plugins/weft-local/internal/gates/release_shipped.go`.
- `{{invoke "auth" "status"}}` and `{{invoke "worker" "list" "view" "\"registry\""}}` do NOT always return
  provenance rows, `primer_status`, or `policy_owner`. A plugin that does not
  implement the provenance capability returns none of them.

**Absence of provenance fields is not evidence that primer ordering passed.**
An inability to evaluate is not a pass — see the KB decision on components that
cannot judge their subject.

## Work-session provenance status

The host defines a domain-neutral, tested status schema for plugins that report
work-session provenance. The bundled weft-local plugin implements it by
evaluating its live prerequisite policy for each active task session. This is a
status view, not a second completion or deploy gate. Another installed plugin
need not implement the capability (the `active_provenance` method), so treat
every field below as conditional on the active plugin.

When a provider does implement it, `{{invoke "auth" "status"}}` may include a
`provenance` array (and, with `verbose=true`, the same rows under
`diagnostics.provenance`), and `{{invoke "worker" "list" "view" "\"registry\""}}` may include
`active_work_sessions`. When exactly one row is returned, a provider-backed
response may mirror `primer_status` and `policy_owner` at the top level. Those
mirrors are conditional, never universal.

```jsonc
{
  "config_mode": "basic",
  "active_mode": "local",
  "primer_status": "ok",            // conditional top-level mirror
  "policy_owner": "weft-local",     // conditional top-level mirror
  "provenance": [
    {
      "active_session_id": "ws-abc",
      "task_id": "task-1",
      "agent_id": "agent-1",
      "baseline_sha": "deadbeef",
      "started_at": "2026-05-31T12:00:00Z",
      "primer_status": "ok",
      "primer_status_detail": "(plugin-supplied human-readable text)",
      "policy_owner": "weft-local",
      "next_action": ""
    }
  ]
}
```

### Field reference

| Field | Type | Notes |
|-------|------|-------|
| `active_session_id` | string | Work-session ID. Empty when `primer_status="no_active_session"`. |
| `task_id` | string | The task the session was opened against. Empty for release-scoped sessions. |
| `release_id` | string | The release the session was opened against. May be empty. |
| `agent_id` | string | Agent that opened the session. |
| `baseline_sha` | string | Workspace git commit at session start. The reporter does not compare it to current HEAD. |
| `started_at` | RFC3339 string | When the session was opened. |
| `primer_status` | string | One of the reserved values below. |
| `primer_status_detail` | string | Plugin-supplied human-readable explanation. Detail is the legal home for plugin vocabulary. |
| `policy_owner` | string | Plugin name owning the policy (e.g. `weft-local`). |
| `next_action` | string | Operator-actionable next step. |

The status surface NEVER includes a field whose NAME contains SDLC vocabulary
like `design_status`. That guarantee is enforced by tests on both
`internal/mcp.ProvenanceStatus` and `internal/authconfig.ProvenanceRecord`.

### PrimerStatus values

The canonical set. Plugins MAY add values; these are the universal ones. A
value's presence means only that the active provider produced it — it does not
turn the status report into a completion or deploy guarantee.

| Value | Meaning |
|-------|---------|
| `ok` | The provider evaluated its current policy and found no unmet prerequisite. |
| `missing` | The provider's current prerequisite policy reports a required primer as unsatisfied. |
| `dirty_baseline` | Session opened against a workspace with uncommitted changes. |
| `session_mismatch` | RESERVED for a future worker-handshake match check. |
| `no_active_session` | The provider found zero active work sessions. Synthetic single-row response. |
| `unknown` | The provider could not evaluate the policy. Distinct from `ok`. |

## Operator guidance

- Follow claim-first dispatch: claim the task before work or dispatch begins.
- Keep one implementing context responsible for the primer, the review
  iteration, and the implementation. If you delegate code writing, the delegate
  owns that whole sequence; the supervising context remains the reviewer.
- If the original author is genuinely unavailable because they crashed, timed
  out, or were reassigned, an audited handoff is the sanctioned exception.
  Follow `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for its claim-time procedure.
- Do not start implementation before the primer is APPROVED. That is the
  boundary that matters, and it is the one weft-local checks
  (`approved_design_if_required` on `claimed → in_progress`).
- Treat a completion rejection's text as authoritative: it names the origin it
  found and what would satisfy it.
- Do not infer a completion or deploy guarantee from status fields, and do not
  infer a pass from missing status output.

## See also

- `{{invoke "docs" "get" "topic" "design-documents"}}` — the SDLC plugin's primer kind
- `{{invoke "docs" "get" "topic" "agent-onboarding"}}` — full agent workflow
- `{{invoke "docs" "get" "topic" "agent-supervision"}}` — coordinator responsibilities
- `{{invoke "docs" "get" "topic" "multi-executor"}}` — executor/worker dispatch that preserves
  this same sequence
- `docs/architecture/verification-pipeline.md` — pipeline composition + typed
  coverage theory

## Worker evaluator availability

The `on_unavailable` policy on a gate binding decides what happens when an
evaluator cannot answer. Its accepted values and its default are generated from
`core/process` into `{{invoke "docs" "get" "topic" "custom-workflows"}}`; read
them there rather than from prose. `allow_if_unresolved` permits progress only
for gates absent from both active owners' declarations (class `unresolved`);
declared evaluator failures (class `unavailable`) escalate. The pre-existing
policy values are reason-agnostic. The audit keeps unavailable outcome,
unchanged reason, class and effective action. This runtime policy is separate
from design approval enforcement and authoring-only `allow_unresolved`.
