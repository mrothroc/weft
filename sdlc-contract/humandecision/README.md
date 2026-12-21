# Human decisions v1

## Plugin authors

Advertise `storage:human-decisions-v1` only when the selected storage provider
serves **all** of this contract. Check both that declaration and the same
provider's `decisions` schema for the five actions, `view=requests` and version
1. Verify the serving identity and response version. Never fill missing
operations from a second provider. Older calls keep their existing defaults.
No workflow field or daemon protocol change is needed.

Use `weft decisions <action>` with kebab-case flags or the `decisions` MCP
tool with `action` and snake_case arguments. New calls accept integer
`contract_version` (default 1). Every success includes `contract_version: 1`.
Reject other versions before writing with `FAILED_PRECONDITION`. Reject
unexpected or duplicate fields, nulls and invalid parameters with
`INVALID_PARAMS`. Authorize every operation. Return `NOT_FOUND` for unknown
or inaccessible IDs.

| Action | Arguments and result |
| --- | --- |
| request | Require `project_id`, nonblank `question` and an ordered, nonempty `options` array of `{key,label}` with distinct case-sensitive keys satisfying `ValidateOptionKey` and nonblank labels. Only `subject_kind=project` (default) can be created by callers. Return a fresh pending request. |
| list | Specify `view=requests` and project, workspace or explicit `all_projects` scope. Filter by `state` (default pending, answered, cancelled or all), `subject_kind` or `task_id` (implies run). Reject incompatible filters. Order authorized results by `created_at,request_id` ascending before paging once. Return `items`, `pagination` with limit, offset, count and has_more, and scope/filter echo. Fail closed if a configured source is unavailable. |
| await | Require `request_id`. Integer `timeout_seconds` defaults to 10, range 0–20. Return `{contract_version,request,timed_out}` immediately on terminal state or at the final snapshot. Zero reads once. Only pending at expiry sets timed_out. Propagate caller cancellation. |
| answer | Require `request_id`, `option` (a stored key), `decided_by="human"` and optional string `note` (default empty). Return the answered request. |
| cancel | Require `request_id` and optional string `note` (default empty). Return the cancelled project request. Run cancellation fails with `FAILED_PRECONDITION`. |

Requests contain `contract_version,request_id,project_id,subject_kind,question,options,requested_by,created_at,updated_at,state`.
Keep the question, choices and creation facts immutable. Provider timestamps
are UTC RFC3339 with nine fractional digits. Pending has equal times and no
receipt. Terminal `updated_at` equals the receipt time. Add exactly one of

* `answer` with `request_id,option,note,decided_by,actor,decided_at,knowledge_decision_id,effect`
* `cancellation` with `actor,note,cancelled_at`

Derive the actor from the authorized session (local stdio uses `operator`).
The human role is a declaration. Never let clients set actor, timestamps,
effect or knowledge ID. Serialize settlement at the owner. Persist one audit
and link one searchable knowledge decision for an answer. Include the full
request ID and choice in its title, scoped to the same project. Cancellation
creates no knowledge entry. Project answers have effect `recorded`.

Replay exactly `(owner,request_id,option,note,decided_by,actor)` after decoding
without trimming or normalization, including after restart. An omitted note
equals empty. Return the original receipt without repeating effects. Identical
cancels replay by owner, ID, actor and note. All other well-formed attempts
against terminal state return `CONFLICT` with message `decision already settled`
and details `{error_kind:"decision_answer_conflict",request_id,state}`.

A `run` is one producer-bound escalation occurrence with `task_id`,
`escalation_id` and `run_id` when known. Deduplicate delivery by occurrence.
Preserve option order and labels with stable `choice_1`, `choice_2`, … keys.
Skip blank labels without renumbering. Offer `handoff` if none remain and
`record` for text only (nonblank note). Show each effect. Only the existing
guarded resolver can produce `redirected`. Unbound choices are record-only.
Retain pre-v1 resolutions as answered with `legacy=true` and
`legacy_resolution:{answer,resolved_by,resolved_at}` without inferring a key.
Reserve standalone task and release subjects for later versions.

### Hosted providers

A provider whose state spans separate services deploys compatible readers and
handlers in every service first. Verify live support before publishing the
plugin or sending new fields. Preserve IDs and
map proposed requests by provenance, superseded cancellations and recorded
choices separately from unrelated knowledge proposals. Route existing UI and
legacy operations through the same authenticated conditional settlement.
Prevent generic writes from overwriting the winner. Commit answer, knowledge
and handoff together or use durable deduplicated delivery across services.
Await must see the committed choice. Withhold v1 while any peer lacks support.

## Conformance

Import `wefthq.dev/weft/sdlc-contract/humandecision` and call
`humandecision.RunConformance(t, adapter)` from a Go test. Implement
`Observe(humandecision.ConformanceT, humandecision.Scenario) humandecision.Observation`
against real provider operations in a fresh project per case. Use the supplied
question, ordered choices and note. Report observed fields below, leaving
unused fields zero. Codes follow operation order except race (success first).
`conflict` below means `CONFLICT/decision_answer_conflict`. Check additional
principal changes on providers supporting multiple identities. Run all cases
without skips before claiming v1, alongside provider transport tests.

| ID | Exercise | Required evidence |
| --- | --- | --- |
| version | Request with version 2 then 1 | FAILED_PRECONDITION, version 1 and one pending |
| create | Ask with both options | Identified pending project request, ordered first and second keys, requester and time |
| invalid | Blank question, empty choices, duplicate key, blank key, forged run, release | Six INVALID_PARAMS, no pending row |
| scoped-list | Project and run with tied times, pages and foreign project | Ordered project and run once, no foreign result |
| bad-answer | Absent ID, missing role, unknown then wrong-case key | NOT_FOUND then three INVALID_PARAMS, unchanged |
| wait-answer | Park waiter then answer second with note | Matching answered receipts and IDs, second, check totals, human, actor, timestamps and link |
| wait-timeout | Zero and controlled finite waits then caller cancellation | Two timeouts, cancelled transport, unchanged pending |
| replay | Reopen and retry | Same receipt, one audit and knowledge record |
| conflict | Change option then note | Two conflicts, unchanged winner and one knowledge record |
| race | Two clients choose different options | OK and conflict, durable answered winner matches success, one audit and knowledge record |
| cancel | Cancel twice with waiter, answer cancelled, cancel answered | Matching cancelled receipts, two conflicts, no knowledge for cancellation |
| knowledge | Search full ID here and elsewhere | One linked second choice here, zero elsewhere |
| run | Deliver twice, answer redirect twice | Identified answered occurrence, same receipt, one redirect, audit and knowledge record, no pending alias |
| protected-run | Cancel run then attempt stale or claimed handoff | FAILED_PRECONDITION then refused, unchanged with no effects |
| legacy | Use pending alias and inspect resolved history, try overwrite | Answered with attribution, unchanged history, conflict, no redirect |
| interrupted | Fail knowledge insert then retry | Refused and unchanged before retry, then answered with one audit and knowledge record |

## Optional pending summary

Providers supporting reminders serve
`weft decisions list --view requests --state pending --summary` as plain
CLI text. With no scope flag, authorize every project in the injected
`WEFT_WORKSPACE`. Refuse missing or empty workspaces, all-projects scope,
nonzero offsets and nonpending states. Keep explicit project selection.
This presentation leaves structured v1 reads unchanged.

Call `PendingDecisionSummary` with a page reader over authorized v1 requests
in list order. Project each request into `SummaryRequest`. Honor the offset
and return an empty page only at the end. Limit controls internal page size.
Fail on any source error without writing partial text. Return the result as
CLI control stdout. Run `RunSummaryConformance(t, renderer)` to check the
exact bytes and failure behavior.

The Stop script depends on UTF-8 lines terminated by LF, decimal workspace
totals (including zero), fixed guidance and one row per request beginning
with `- ` and a JSON string ID. All fields are JSON strings. Blocking runs
precede project requests, using the task when the run ID is unknown.
Session filtering and the count of withheld rows belong to the script.
