# CLI JSON output and serving plugin identity

Use `--output-format json` on every registered CLI `list`, `get`, and
`search` command, including qualified actions such as `tasks list_queue`.
Successful JSON reads write exactly one JSON value to stdout. Notices and
diagnostics, including pagination, plugin build-version, cache, and
deprecation messages, go to stderr.

```sh
weft releases list --all-projects --output-format json
weft docs get platform-overview --output-format json
weft knowledge search --query example --all-projects --output-format json
```

The host keeps `--output json` and `-o json` on `docs get`, `docs list`,
`plugin list`, and `workspace list`. An explicit `--output-format` selects
the view when paired with those aliases. Existing boolean `--json` output
aliases on `worker list` and proxied `list` remain supported. A proxy schema
may instead expose `--json '<object>'` for plugin input. That form can be
used with the host selector.

`config list` emits an object of effective values keyed by setting name,
and `config get` emits the effective JSON value for one key. Unset plugin
settings appear as `null`. `plugin search` emits an array of matching
registry entries, including `[]` when the search has no matches.

Foreground dispatch emits `outcome=engine_rate_limited` for a confirmed
adapter-classified rate limit, and `outcome=engine_unauthenticated` for a
confirmed adapter-classified credential failure; the latter's diagnostic carries
`reason_code="ENGINE_UNAUTHENTICATED"` and a login remedy in `next_step`. Exit
code 5 is shared with `failed` and `execution_timeout` because it represents the
execution failure family.
A confirmed engine exit can include an `engine_failure` line. For
`ENGINE_CRASH`, the quoted `stderr_tail` includes the process exit status,
redacted stderr and, for empty or warning-only stderr, a labelled stdout
excerpt when available. `stderr_truncated` covers the whole diagnostic.

The completed run's object also carries the gate roster that actually ran as
`gates`: one entry per gate with its `name` and, when the runner evaluated that
gate individually, its `verdict`. `gate_roster_source` reports where the roster
came from (`contract`, `evaluations` or `unobserved`). The finalizer terminal
report remains in `provider_terminal` and `report_kind`. When the `code_review`
gate was unavailable and passed by policy with no verdict, the completed text
outcome carries `code_review_status=not_performed` with the notice
`completed without code review`, and the JSON outcome carries
`"code_review_status":"not_performed"`. A run whose code review produced a
verdict omits both.

A confirmed ad hoc execution timeout returns `execution_timeout` and exit 5.
When the managed branch holds a recovery snapshot, its `result_reference`
stays a `git_branch`, with `result_kind="uncommitted_snapshot"` and the full
snapshot OID in `head_commit`. The text form prints
`result=uncommitted_snapshot`. The optional `snapshot_status` can be
`clean`, `no_eligible_changes`, `drain_unproven`, `capture_failed`,
`publication_unconfirmed`, or `inspection_record_unavailable`. When
`snapshot_deadline_exceeded` is true, use the retained workspace to recover
the files before redispatch. These fields describe recovery material.

`weft run inspect --root <project> --run-id <id>` reads the run's retained
terminal record from the host database and emits one JSON object with the run
ID, attempt, `terminal_confirmed` boolean, `diagnostic` (the engine-exit
diagnostic, or `null` when the reason carries none) and `terminal` (`kind`, and
for a fail the recorded `reason`). An adapter-classified failure, such as an
engine authentication error, therefore still reports its reason. With no
terminal or snapshot observation the command refuses and exits nonzero. A
staged termination can be available from terminal preparation before
acknowledgment. An ad hoc snapshot observation adds the same optional
`result_reference` as foreground dispatch, including after supported branch
removal. When the snapshot observation predates terminal confirmation, the
response has `terminal_confirmed=false` and omits `terminal` unless matching
prepared terminal evidence exists. Host-recorded gate evaluations also report
`code_review_status=not_performed` for a waived unavailable `code_review` gate
with no verdict, matching the foreground outcome; a code-review verdict omits
the field. A task-backed run has no host-recorded evaluations, so the field
comes from the run's published terminal outcome. The host command carries no serving-plugin metadata.

In `weft tasks dispatch --json` and `weft run inspect`, each host-recorded
`gate_evaluations` entry includes `effort` when set for that invocation.
Unset and historical missing values omit the key. For task-backed history
use weft-local's `tasks list_gate_evaluations`.

`weft adhoc issuer-context --plugin <id> --root <absolute-root> --json` is a
host-owned provisioning export. It emits one closed public object on stdout,
without serving-plugin `_meta`. Refusals emit one safe
`{"error":{"code":"...","message":"...","details":{"error_kind":"..."}}}`
object on stderr and exit nonzero, with empty success stdout. Startup, progress,
DEBUG and teardown diagnostics remain private. Its versioned schema and
verification-only contract are documented in
[ad hoc issuer context](adhoc-issuer-context.md).

The new `EVIDENCE` column in `weft worker list` accompanies the table's
`STATE` and `LOCATION` columns. Use
`weft worker list --output-format json` for programmatic reads.
The default and `--output-format table` render the human table. Explicit
selectors must agree, and unsupported formats are usage errors.

Worker list JSON is one host-owned object with a `workers` array, optional
`observed_at` for the process-drain snapshot, and no serving-plugin metadata.
Each roster item carries `status`, `location`, and `evidence_level` from
the same row used in the table. Diagnostic-only items retain their drain
details and omit these three roster fields. Nested process-drain states have
their own contract. An empty listing emits `"workers":[]`. The local MCP
roster adds `evidence_level` alongside its existing `state` field.
See [worker roster evidence](worker-lease-lifecycle.md#worker-roster-evidence).

`weft worker fleet list --config FILE --output-format json` emits one closed
host-owned object with `version: 1` and an `enrollments` array. Each item
shows the committed worker and enrollment IDs, project, endpoint, launcher
profile, native scope, revision, state, fingerprints and timestamps. An
empty result uses `[]`. The summary omits key paths and key material.

`weft worker fleet enroll WORKER_ID --config FILE --print-ssh --json` emits
one version 1 setup object with `known_hosts` (an array of public host pin
lines) and `authorized_keys` (one restricted public client-key line). Setup
does not activate an enrollment. `rotate --print-ssh` and `re-enroll
--print-ssh` emit the same object for the successor key or the replacement
proposal.

The mutations `enroll`, `rotate`, `revoke` and `re-enroll`, run with
`--json`, emit one closed version 1 object: `operation` (`enroll`, `rotate`,
`rotate-abort`, `revoke` or `re-enroll`), `enrollment` (the committed summary
`list` emits for that worker), and `remove_authorized_keys`, the client key
fingerprints the operator should now remove from the worker host. It is `[]`
when there are none. Fleet administration refusals exit nonzero with empty
stdout and one `{"error":{"code":"...","message":"..."}}` object on stderr.
The message is a fixed, actionable text; remote and tool output is never
relayed. `FLEET_PEER_UNAVAILABLE` alone adds `details.remote_exit_status`, the
exit status of the worker host's forced command. See [fleet enrollment](fleet-enrollment.md) for each command's
guarantees.

Every fleet command takes an operator-owned JSON file outside checkouts. It contains
the canonical `project_root` and a `workers` object keyed by worker ID.
Each worker proposal supplies `enrollment_id`, `host`, `port`, `login`,
`host_public_key_files`, `identity_file`, `launcher_path`, `launcher_profile`,
`capacity`, `engines`, `native_scope_id`, `expected_build` and
`expected_contract`.

Proxied plugin commands normally print the plugin payload as JSON. When the
emitted payload is one complete JSON object, the host adds:

```json
{"_meta":{"serving_plugin":{"id":"example-provider","origin":"installed","version":"1.2.3"}}}
```

The loader supplies `id` from the selected manifest name, `origin` from its exact
source (`project`, `user`, `installed`, `embedded`, or `bundled`), and `version`
from that manifest. Identity follows the selected transport, including failures.
The version is a declaration, not a binary attestation or proof of successful
execution. MCP carries the same fields in result `_meta.serving_plugin` without
changing plugin-controlled content text.

Consumers must first check that the payload is a top-level object before reading
`_meta.serving_plugin`. Arrays and scalars are emitted unchanged and have no
injected identity. Prose and streams containing multiple JSON values, including
multiple-object JSONL output on commands such as `doc-regions verify`, are also
unchanged in ordinary passthrough. A future opt-in envelope flag for
array/scalar provenance is out of scope.

`weft engines scorecard --project-id <id> --output-format json` emits one host-owned JSON array of rows ordered by engine, model, effort and gate. Each row carries `engine`, `model`, `effort`, `gate`, `evaluations`, `first_attempt_pass_rate`, `omega` and `stable` from the active daemon provider's omega computation. Records without effort appear with `effort:""`; an empty store emits `[]`. Text output renders the same ordered rows, or an explicit no-data line and exit 0 when empty. `--since` accepts RFC3339, a positive duration or whole days and rejects malformed values as a usage error.

The host reserves the top-level `_meta` key in object passthrough. A plugin object
already containing that key, even null or empty, is refused with
`PLUGIN_RESULT_META_COLLISION` and a nonzero exit status. Nested `_meta` keys are
allowed. Refusal is an output failure after execution; it does not undo plugin
side effects and the host does not retry the call automatically. The host appends
`_meta` as the last top-level key and preserves the surrounding payload bytes,
including whitespace, number spellings, string escapes, and newline framing.
The only payload substitutions are CLI guidance command strings described below.
Consumers must parse JSON and read fields by name.

For object stdout, the proxy renders `pattern_guidance.required_actions[].command`
in CLI syntax when it can bind the complete action to the live CLI schema. An
action without a verified mapping keeps its original string. Replace quoted
placeholders such as `'<progress>'` with actual values before running a template.
When an action or free-text example in `pattern_guidance` still uses MCP
syntax, stderr labels the remaining examples. The CLI leaves guidance prose
and the separate `workflow_guidance` field as supplied by the plugin. MCP
clients receive the original guidance.

Proxied list actions accept `--output-format json|table` and default to
`table`. The renderer uses the `items` array
when that key is present. Otherwise, it uses the sole top-level array of
objects, including an empty array. If it cannot identify the rows, the
command uses passthrough and prints a one-line notice on stderr.

A list or search in explicit JSON mode writes a pagination notice to stderr
when the result reports `has_more:true`. The default list table also emits
that notice when it recognizes the rows. The renderer reads the nested
`pagination` object when present and otherwise uses top-level fields. It
adds `returned`, `count`, or the number of recognized rows, in that order,
to `offset` to suggest the next `--offset`. JSON results keep their pagination
fields. Tables and notices carry no injected metadata. An explicitly supplied
boolean `--json` must agree with the list selector. Disagreement or an
unsupported format produces a usage error.

weft-local can close a public list or search page early to stay within
`list.max_page_bytes`. Full row fields and existing response envelopes
are preserved. For JSON output, follow `has_more` and advance by the
actual row count even when it is below `limit`. For bare arrays such
as `tasks list_work_logs`, advance by the array length and stop at an
empty array. See [plugin configuration](../architecture.md#plugin-contributed-config-keys).

Plugin CLI-control envelopes are unwrapped first. Complete objects in their
actual stdout and stderr streams receive identity. A valid JSON result may
accompany a nonzero provider exit, such as a `doc-regions list` findings report.
Explicit JSON reads refuse missing stdout, prose, or multiple values with
`INVALID_PLUGIN_OUTPUT` on stderr and empty stdout. A nonzero exit declared
by the provider is retained for that refusal. Failures before a result also
leave stdout empty. Routed JSON errors identify the selected plugin on stderr.
Preselection failures, blocked routes, host-owned commands and host-rendered
text views have no serving plugin identity.

The host reserves `--output-format` for read commands and the ad hoc dispatch
outcome below. Admission rejects proxied schema properties that map to this
flag. weft-local's schema-owned `--output` still selects the export file path
and the doc-regions `json` or `jsonl` selector.

When no auth provider is active, `auth status` exits 0 and emits one host-owned
JSON object on stdout. It reports the active mode, config scope, and capability
sources from the same status operation as the MCP `auth` tool with
`action=status`. An active auth provider keeps the terminal's human-readable
session display. Use `auth status --diagnose` in a terminal for config scope
and auth diagnostics on either kind of installation.

The bundled code-review payload uses `path_resolution` for `daemon_cwd`,
`files_resolved_from`, and `agent_hint`, in both synchronous and asynchronous
responses. There is no legacy `_meta` alias for those diagnostics.

Host `adhoc enroll --json` emits the closed version 1 object
`{version, source_root, issuer_id, issuer_epoch}` without serving-plugin metadata.
It is a host enrollment snapshot; provider allowlisting uses the separate
`adhoc issuer-context` export.

## Foreground dispatch

`weft tasks dispatch --placement adhoc --output-format json` writes one final
object to stdout. Its `outcome` and `exit_code` match the foreground text
contract. Refusals and failures may include `error_kind`, `cause`, and
`next_step`. Provider errors also carry their public `code`, `message`, and
`details` when available. The optional `recovery` object identifies retained
material or an incomplete scan. Live text events are suppressed in this mode.
The object is host-owned and carries no serving-plugin `_meta`. The relayed
provider fields are that provider's public diagnostic, not plugin passthrough.

## Report-only reconciliation

Run `weft reconcile --kind sample --id 7 --target ready` for text. Add
`--output-format json` or `--json` for a single version 1 object. The
selected daemon must also own storage and advertise `daemon:reconcile-v1`.
Reconciliation changes no entity, run or lease. It never executes advice.

A successful response includes `entity`, `process_name`, `current`, `target`,
`status` and an `items` array, empty when there are no findings. A
`next_transition` report includes the selected `next` edge and its gate
items in binding order. An `at_target` report omits the edge. Both may
include [runtime observations](worker-lease-lifecycle.md#report-only-runtime-observations).
An optional `remedy` pairs a display-only command with `required_authority`
(`agent` or `operator`). For example, a provider might suggest this item.

```json
{"source":"run","kind":"gap","run_id":"r7","reason":"run_parked","diagnostic":"Continuation awaits a decision or authorized resumption","remedy":{"command":"sample inspect r7","required_authority":"operator"}}
```

| Exit | How to read the result |
| --- | --- |
| 0 | Inspect the report for findings and incomplete runtime coverage. Violations, gaps, expensive gates and explicit evaluation skips do not change the exit status. |
| 2 | Read the full report. At least one gate could not be evaluated because of an error, including unavailable observation, invalid declarations or results, and deadlines. |
| 1 | Request refusal or operational failure. A JSON refusal has `version`, `status` set to `refused`, `reason` and `diagnostic`, without a punch list. |

No result grants permission to transition.
