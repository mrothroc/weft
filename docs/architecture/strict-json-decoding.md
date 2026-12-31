# Strict JSON decoding

`core/jsonstrict` owns strict-json-v1. The host and bundled plugin upgrade
together. Out-of-tree providers must upgrade their copies of these decoders;
there is no fallback for legacy field names or extra wire fields.

`Decode` validates original bytes before decoding a complete owned type. Every
object rejects exact duplicate keys and keys equal under `strings.EqualFold`,
including objects inside arrays, maps, `json.RawMessage` and `any`. Escaped keys
are compared after JSON unescaping. Struct keys must exactly match their JSON
tag, or the exported Go field name when no tag supplies a name. Unknown fields,
invalid UTF-8 and multiple values are refused. Errors identify strict-json-v1
and a rule without including values. Credential adapters redact key paths too.

Wire contracts between weft components and engine-authored blocks are distinct
boundaries. The [engine-authored block policy](engine-authored-blocks.md) names
which blocks stay strict and which refusals are correctable findings.

Reflection metadata is cached per type. Embedded structs follow the standard
library's promotion, tagged dominance and ambiguity rules. The exact `json:"-"`
tag ignores a field; `json:"-,omitempty"` names a field `-`. Omission tags affect
encoding, not acceptance. The `string` option retains standard scalar conversion.
Pointers, slices, arrays and string-key maps retain ordinary null behavior.
Nonstring map keys and text-unmarshaling map keys are unsupported because their
normalization could merge distinct keys. Open values remain open, with recursive
collision validation. Custom unmarshaling never bypasses structural validation;
scalar representations such as `time.Time` strings remain supported. Decoding
uses a fresh value and assigns only after success.

`Validate` checks open JSON without inventing a schema. `Object` additionally
rejects aliases of exact classification keys. `Project` selects the declared
fields of a deliberately open object, then strictly decodes the selection.
Projection is for schema/configuration readers and explicit open envelopes; a
full authority receipt must always use its complete decoder. Existing limits,
required fields, semantic checks and non-null evidence contracts stay with the
caller. Runevidence retains depth 32 for closed prerequisites and snapshots;
open workflow evidence supplies explicit limits. Compared database timestamps
continue to use `core/timefmt`.

For example, `worker_gate_evaluation.record.gate_reason` remains optional.
Schema version 2 adds the optional string `effort`. Older strict decoders
reject an unknown key even when its value is empty. The host sends version 2
to providers declaring `daemon:gate-evaluation-v2`. For other providers it
projects an empty-effort record to version 1 before serialization and refuses
delivery of a named effort locally. Ship matching host and provider builds.

The MCP task-status read path decodes the provider's `gate_evaluations` response
with plain `json.Unmarshal`. An older host ignores an unknown `gate_reason`.
An upgraded host accepts its absence and omits the resulting empty string from
task-status JSON. [Task-status response fields](daemon-stdio-protocol.md#dispatch-gate-lines-and-mcp-task-status)

## Resource limits

All four entry points accept the same options: `Validate(raw, options...)`,
`Decode(raw, out, options...)`, `Object(raw, markers, options...)` and
`Project(raw, out, options...)`. Object takes a marker slice. Project forwards
options both to the original object validation and to decoding the selected
fields; an opaque selected field must not silently restore the default limits.

The defaults remain **4 MiB** (`DefaultMaxBytes`) and **256 levels**
(`DefaultMaxDepth`, root at depth zero). Input length includes whitespace.
Validate checks length before UTF-8 scanning or parsing; Decode shares this
preflight before reflection or custom methods. Refusals are `*jsonstrict.Error`
with rule `size`, root path and offset zero. Inside the helper, refusal costs
constant allocation; callers still own reading and allocating input buffers.
WithMaxBytes explicitly replaces the byte bound, including at Object/Project.
A zero byte limit permits no JSON value; negative limits refuse all input.

Closed, shallow DTOs use depth 256. Open schemas, metadata, configuration,
events, gate results and mixed request envelopes explicitly use
`WithMaxDepth(CompatibleMaxDepth)`, where CompatibleMaxDepth is **10,000**,
preserving encoding/json's nesting acceptance. The 130-level user-authored
schema regression has depth 261 and is only 5,347 bytes: fixture corpus depth 8
cannot establish a bound on arbitrary user schemas. Workflow/process definitions
and opaque values also require the compatible limit at their enclosing decoder,
not just when a selected child is later decoded. Runevidence retains depth 32
for its closed prerequisite/snapshot DTOs, while its four open workflow-evidence
calls explicitly request depth 10,000. The synthetic 2,000-level allocation
probes request their depth explicitly, independently of default policy.

Open boundaries explicitly use **64 MiB** (`OpenMaxBytes`), unless a documented
smaller ingress bound applies. Inputs over 64 MiB are now deliberately refused
with the typed `size` rule; a caller needing more must pass an explicit option.
This is a new finite resource policy, not a claim that all valid user JSON is
smaller. A valid schema with a 5 MiB description passes actual route registration
under the open cap; it failed under the closed 4 MiB default. The 64 MiB limit
is inclusive, as tested at exactly 64 MiB and one byte above it.

Registered pluginserver tool bridges retain 4 MiB, exceeding their 1 MiB frame
source bound. No input that can pass that smaller source gains a new byte
refusal there. Workflow gate evidence also has typed in-process callers, so it
uses 64 MiB throughout its original-map validation, root normalization, context
decode and script-input projection. The generic runevidence wrapper forwards
these explicit options while retaining 4 MiB/depth 32 for closed inputs. Generic reusable APIs, including schemas, events, config,
metadata, workflow/process requests and open gate results, use 64 MiB for paths
without a smaller ingress cap. This is the helper policy, not necessarily the
effective end-to-end bound: framed paths can bind much earlier.
Transport and script capture remain bounded to 1 MiB, file-backed attestation
findings to 256 KiB, owner records to 8 KiB. The strict budget ledger is 344,926
bytes at depth 5. These facts support the closed defaults; corpus measurements
alone do not bound open user-authored values.

The repeatable sweep starts with every production import of core/jsonstrict,
then enumerates every Validate/Decode/Object/Project call, follows opaque fields
and projections to their enclosing entry point, and classifies their complete
shapes. auth_exec imports only the error type and has no parsing call. The
following table lists all 58 direct shared-helper calls, including each
original-byte classifier/projection and selected typed decode. There are 38
calls at 64 MiB/depth 10,000; three stdio-bounded open calls at 4 MiB/depth
10,000; 16 closed calls at 4 MiB/depth 256; and one runevidence wrapper whose
limits depend on its explicit caller options. Its seven callers are listed
separately to make the open/closed split reviewable.

### Ingress bounds used in the tables

The effective byte bound depends on the path. References below identify the
actual reader or preflight, rather than inferring a bound from DTO ownership.
A frame limit covers the **whole envelope**, including framing and JSON encoding
overhead; its contained params/result therefore have less space. A later send
limit does not bound an earlier local parse. Depth and byte policies in the
following tables are unchanged.

- **Provider stdio**: 1 MiB scanner ceiling, from
  [`transport.defaultReaderBufferSize`](../../core/plugin/transport/frame.go#L9),
  enforced by `NewReader`'s `Scanner.Buffer`; the bundled
  [`Server.Serve`](../../plugins/weft-local/pluginserver/server.go#L43)
  uses that default without `WithBuffer`. This bounds incoming requests.
- **Host stdio**: plugin responses have a separate 1 MiB scanner ceiling in
  [`StdioTransport`](../../internal/plugin/transport_stdio.go#L268).
  It bounds responses before routing and strict result decoding.
- **HTTP/direct**: [`HTTPTransport.Send`](../../internal/plugin/transport_http.go#L149)
  reads response bodies with uncapped `io.ReadAll`; request construction uses
  `bytes.NewReader` without a byte ceiling. [`EmbeddedTransport.Send`](../../internal/plugin/transport_embedded.go#L61)
  calls the handler directly. Neither supplies a smaller byte bound; the helper
  cap binds on these paths. No remote HTTP server limit is assumed.
- **MCP/CLI**: host MCP stdin is separate from plugin stdio.
  [`NewStdioServer`](../../internal/mcp/server.go#L214) uses the dependency pinned
  in [`go.mod`](../../go.mod#L10), `mcp-go v0.28.0`; its
  `server/stdio.go`, `StdioServer.readNextLine`, uses `ReadString('\n')`,
  without a byte ceiling. CLI argument size depends on the OS, with no smaller
  repository-enforced numeric cap. A subsequent plugin stdio hop still has its
  own 1 MiB frame ceiling. Neither entry path establishes a universal 1 MiB cap.
- **Schema sources**: local manifests use uncapped `os.ReadFile` / `io.ReadAll`
  in [`discovery.go`](../../internal/plugin/discovery.go#L195), including the
  disk file reader at line 321. Direct [`Register`/`Replace`](../../core/routing/registry.go#L48)
  and [`Flatten`](../../core/routing/schema.go#L132) have no smaller input cap.
  Schema bytes obtained in plugin stdio responses are instead already bounded
  by **host stdio**. HTTP/direct sources have no smaller reader cap.
- **Config files**: [`readFileFn = os.ReadFile`](../../internal/config/config.go#L212),
  used by `Load` and raw-map resolution, has no read-size cap. The first strict
  original-object decode supplies the 64 MiB bound; selected fields inherit it.
- **Durable evidence**: SQLite [`getLatestStructuralDesignReview`](../../plugins/weft-local/internal/storage/sqlite/design_attestations.go#L302)
  reads receipt strings without a byte preflight. Receipts can be
  [constructed and marshaled in process](../../plugins/weft-local/internal/service/review_results.go#L359),
  so no universal prior frame limit applies to stored rows. The helper at each
  read binds. The separate [256 KiB findings-file reader](../../plugins/weft-local/handlers_design_attest.go#L126)
  bounds that file's contents only, not an entire receipt or request.
- **No-change evidence**: [`NoChangePayloadBytes = 16384`](../../plugins/weft-local/internal/gatecatalog/run_evidence.go#L6)
  is checked before `StrictDecode` in [`ParsePayload`](../../plugins/weft-local/internal/gates/runevidence/payload.go#L82).
  The stdout path selects a 64 KiB suffix (`NoChangeOutputWindowBytes`), then
  applies the same 16 KiB payload bound. Structured `ParseArtifact` first decodes
  its envelope under 4 MiB, then applies 16 KiB to its `no_change` child.

Each row below names the applicable paths using these references. “No smaller
bound” means no smaller repository-enforced byte bound on that path, not that
reading or marshaling has zero allocation cost. Selected or reserialized children
still undergo their own stated helper check; an earlier cap on the original
input is not a promise about expansion during reserialization.

| Call site | Depth | Bytes | Depth rationale | Byte rationale | Effective binding bound by ingress path |
|---|---:|---:|---|---|---|
| `internal/config/config.go:890` | 10000 | 64 MiB | User/project config and plugin configuration maps retain open nested values. | Finite open helper policy; effective ingress bound depends on path. | Config files: uncapped file read; 64 MiB helper binds, with no smaller ingress bound. |
| `internal/config/config.go:919` | 10000 | 64 MiB | User/project config and plugin configuration maps retain open nested values. | Finite open helper policy; effective ingress bound depends on path. | Config files: uncapped file read; 64 MiB helper binds, with no smaller ingress bound. |
| `internal/config/config.go:936` | 10000 | 64 MiB | User/project config and plugin configuration maps retain open nested values. | Finite open helper policy; effective ingress bound depends on path. | Config files: original object already checked at 64 MiB by line 919; selected field also checked at 64 MiB. No smaller file-read bound. |
| `internal/plugin/gates_evaluate.go:141` | 10000 | 64 MiB | Gate results/details and provider extensions contain open evidence. | Finite open helper policy; effective ingress bound depends on path. | Local evidence construction: 64 MiB binds (CLI/MCP/direct have no smaller universal cap). A later provider-stdio request must fit its 1 MiB frame; HTTP/direct forwarding adds no smaller cap. |
| `internal/plugin/gates_evaluate.go:174` | 10000 | 64 MiB | Gate results/details and provider extensions contain open evidence. | Finite open helper policy; effective ingress bound depends on path. | Host-stdio results: 1 MiB whole response frame binds first. HTTP/direct results: 64 MiB helper binds; no smaller reader cap. Typed result decodes follow original response validation. |
| `internal/plugin/gates_evaluate.go:189` | 10000 | 64 MiB | Gate results/details and provider extensions contain open evidence. | Finite open helper policy; effective ingress bound depends on path. | Host-stdio results: 1 MiB whole response frame binds first. HTTP/direct results: 64 MiB helper binds; no smaller reader cap. Typed result decodes follow original response validation. |
| `internal/plugin/gates_evaluate.go:193` | 10000 | 64 MiB | Gate results/details and provider extensions contain open evidence. | Finite open helper policy; effective ingress bound depends on path. | Host-stdio results: 1 MiB whole response frame binds first. HTTP/direct results: 64 MiB helper binds; no smaller reader cap. Typed result decodes follow original response validation. |
| `internal/plugin/tools_handler.go:181` | 10000 | 64 MiB | Tool invocation envelope contains opaque user-authored arguments. | Finite open helper policy; effective ingress bound depends on path. | Embedded/direct HandlerFunc adapter: 64 MiB binds; no smaller ingress reader here (HTTP/direct reference). Forwarding a selected tool to provider stdio subsequently requires a 1 MiB frame; that send does not cap this earlier parse. |
| `core/schema/schema.go:232` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/schema/schema.go:245` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/schema/schema.go:255` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/schema/schema.go:302` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/schema/schema.go:341` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/schema/schema.go:355` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/schema/schema.go:373` | 10000 | 64 MiB | Open JSON Schema, including nested property schemas and extensions. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: host-stdio schemas inherit the 1 MiB response ceiling; local files, HTTP/direct and library callers have no smaller bound, so 64 MiB binds. Branch/property decodes inherit the original schema check. |
| `core/plugin/execution_credential.go:86` | 256 | 4 MiB | Closed scalar credential DTO. | Closed owned DTO; retain the 4 MiB default. | Provider-stdio request / host-stdio response: 1 MiB frame binds. Host credential routing requires stdio (internal/cli/auth_exec.go:285). Direct core decoder calls have no smaller bound; 4 MiB binds. |
| `internal/plugin/gate_router.go:128` | 10000 | 64 MiB | Gate provider result envelope preserves open details/extensions. | Finite open helper policy; effective ingress bound depends on path. | Host-stdio results: 1 MiB whole response frame binds first. HTTP/direct results: 64 MiB helper binds; no smaller reader cap. Typed result decodes follow original response validation. |
| `internal/daemon/adhoclease/operations.go:51` | 10000 | 64 MiB | Operation Value is opaque RawMessage, including domain/user values. | Finite open helper policy; effective ingress bound depends on path. | NewOperation/taskcoord construct and validate bytes locally (operations.go:31; internal/daemon/taskcoord/adapter.go:37): 64 MiB binds, no smaller cap. An operation received via provider stdio inherits its 1 MiB request frame. |
| `internal/daemon/adhoclease/operations.go:267` | 256 | 4 MiB | Complete shallow authority DTO; no open user values. | Closed owned DTO; retain the 4 MiB default. | SQLite receipt read (operations.go:244–263) has no capped reader; 4 MiB helper binds. Locally generated receipts have no universal prior stdio bound. |
| `internal/daemon/daemonproto/codec.go:23` | 10000 | 64 MiB | Generic daemon params include workflow/process definitions, metadata and RawMessage requests; one shared entry point must cover mixed shapes. | Finite open helper policy; effective ingress bound depends on path. | Plugin receiver: provider-stdio 1 MiB request frame binds. Host result decoding: host-stdio 1 MiB response frame binds. Local typed validation and HTTP/direct calls: 64 MiB binds, no smaller reader cap. |
| `plugins/weft-local/pluginserver/gate_evidence.go:61` | 10000 | 64 MiB | Workflow gate projection carries open artifact/evidence extensions. | Typed in-process workflow callers have no frame cap; use the finite 64 MiB open cap. | Provider-stdio gate requests: 1 MiB frame binds. Typed in-process gate callers (gate_evidence.go:170; bridge_gate_registry.go:50) have no frame cap: 64 MiB binds. Projection follows original validation. |
| `core/plugin/daemonproto/task_adhoc_decode.go:15` | 10000 | 64 MiB | Ad hoc envelopes carry opaque request/operation values. | Finite open helper policy; effective ingress bound depends on path. | Provider-stdio requests / host-stdio results: 1 MiB envelope binds, including nested operation payloads. Local taskcoord validation and HTTP/direct paths: 64 MiB binds, no smaller reader cap. |
| `plugins/weft-local/pluginserver/bridge.go:80` | 10000 | 4 MiB | Tool invocation/action extraction contains opaque action-specific user arguments. | Registered stdio bridge receives at most a 1 MiB transport frame; 4 MiB exceeds that source bound. | Registered provider-stdio handler: 1 MiB original request frame binds before this private bridge parse; helper retains 4 MiB. No separate production file/HTTP ingress to these private helpers. |
| `plugins/weft-local/pluginserver/bridge.go:215` | 10000 | 4 MiB | Tool invocation/action extraction contains opaque action-specific user arguments. | Registered stdio bridge receives at most a 1 MiB transport frame; 4 MiB exceeds that source bound. | Registered provider-stdio handler: 1 MiB original request frame binds before this private bridge parse; helper retains 4 MiB. No separate production file/HTTP ingress to these private helpers. |
| `plugins/weft-local/pluginserver/bridge.go:231` | 10000 | 4 MiB | Tool invocation/action extraction contains opaque action-specific user arguments. | Registered stdio bridge receives at most a 1 MiB transport frame; 4 MiB exceeds that source bound. | Registered provider-stdio handler: 1 MiB original request frame binds before this private bridge parse; helper retains 4 MiB. No separate production file/HTTP ingress to these private helpers. |
| `internal/daemon/daemonproto/run_contract.go:38` | 256 | 4 MiB | Complete shallow authority DTO; no open user values. | Closed owned DTO; retain the 4 MiB default. | Host-stdio contract result: 1 MiB response frame binds. Direct decoder / HTTP/direct owner result: 4 MiB helper binds; no smaller reader cap. |
| `internal/daemon/daemonproto/run_contract.go:103` | 10000 | 64 MiB | Dispatch request/contract projections contain workflow/process and raw metadata. | Finite open helper policy; effective ingress bound depends on path. | Selected enqueue request/contract: provider-stdio input inherits 1 MiB frame; local and HTTP/direct inputs inherit DecodeParams 64 MiB check. Projection retains 64 MiB; no smaller local reader bound. |
| `internal/daemon/daemonproto/run_contract.go:117` | 10000 | 64 MiB | Dispatch request/contract projections contain workflow/process and raw metadata. | Finite open helper policy; effective ingress bound depends on path. | Selected enqueue request/contract: provider-stdio input inherits 1 MiB frame; local and HTTP/direct inputs inherit DecodeParams 64 MiB check. Projection retains 64 MiB; no smaller local reader bound. |
| `plugins/weft-local/pluginserver/script_runner_gate.go:92` | 256 | 4 MiB | Closed JSONL finding DTO. | Closed owned DTO; retain the 4 MiB default. | Script stdout: scriptCaptureLimit = 1 MiB (script_runner_gate.go:18,45), plus 1 MiB JSONL scanner ceiling (line 84), bind before the 4 MiB finding decoder. |
| `internal/worker/runtimepath/owner.go:325` | 256 | 4 MiB | Closed owner record, bounded to 8 KiB. | Closed owned DTO; retain the 4 MiB default. | Owner file: MaxOwnerRecordBytes = 8192 (owner.go:30); stat, LimitReader and length checks (315–322) enforce 8 KiB before the 4 MiB helper. |
| `plugins/weft-local/handlers_design_attest.go:141` | 256 | 4 MiB | Closed attestation findings array; the file reader already bounds the whole payload. | Closed owned DTO; retain the 4 MiB default. | Findings file: 256 KiB reader (handlers_design_attest.go:126–139) binds before the 4 MiB helper. |
| `plugins/weft-local/handlers_design_attest.go:176` | 256 | 4 MiB | Closed finding element sliced from the validated array. | Closed owned DTO; retain the 4 MiB default. | Each element is a substring of the 256 KiB file, so the file reader binds before the 4 MiB helper. |
| `core/routing/schema.go:73` | 10000 | 64 MiB | Flatten/Register preserve arbitrary property schemas and unknown schema keywords. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: 1 MiB host-stdio frame binds for transported schemas; uncapped local files and HTTP/direct Register/Flatten callers use 64 MiB. Selected branches inherit original validation. |
| `core/routing/schema.go:183` | 10000 | 64 MiB | Flatten/Register preserve arbitrary property schemas and unknown schema keywords. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: 1 MiB host-stdio frame binds for transported schemas; uncapped local files and HTTP/direct Register/Flatten callers use 64 MiB. Selected branches inherit original validation. |
| `core/routing/schema.go:202` | 10000 | 64 MiB | Flatten/Register preserve arbitrary property schemas and unknown schema keywords. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: 1 MiB host-stdio frame binds for transported schemas; uncapped local files and HTTP/direct Register/Flatten callers use 64 MiB. Selected branches inherit original validation. |
| `core/routing/schema.go:218` | 10000 | 64 MiB | Flatten/Register preserve arbitrary property schemas and unknown schema keywords. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: 1 MiB host-stdio frame binds for transported schemas; uncapped local files and HTTP/direct Register/Flatten callers use 64 MiB. Selected branches inherit original validation. |
| `core/routing/schema.go:239` | 10000 | 64 MiB | Flatten/Register preserve arbitrary property schemas and unknown schema keywords. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: 1 MiB host-stdio frame binds for transported schemas; uncapped local files and HTTP/direct Register/Flatten callers use 64 MiB. Selected branches inherit original validation. |
| `core/routing/schema.go:306` | 10000 | 64 MiB | Flatten/Register preserve arbitrary property schemas and unknown schema keywords. | Finite open helper policy; effective ingress bound depends on path. | Schema sources: 1 MiB host-stdio frame binds for transported schemas; uncapped local files and HTTP/direct Register/Flatten callers use 64 MiB. Selected branches inherit original validation. |
| `core/executor/workspace_worktree_record.go:128` | 256 | 4 MiB | Closed versioned worktree record. | Closed owned DTO; retain the 4 MiB default. | Worktree file uses uncapped os.ReadFile (workspace_worktree_record.go:124); 4 MiB original validation binds, followed by the same 4 MiB typed check. No smaller file bound. |
| `core/executor/workspace_worktree_record.go:162` | 256 | 4 MiB | Closed versioned worktree record. | Closed owned DTO; retain the 4 MiB default. | Worktree file uses uncapped os.ReadFile (workspace_worktree_record.go:124); 4 MiB original validation binds, followed by the same 4 MiB typed check. No smaller file bound. |
| `core/routing/dispatch.go:28` | 10000 | 64 MiB | Invocation arguments and action-selected parameter objects are open user JSON. | Finite open helper policy; effective ingress bound depends on path. | CLI/MCP/direct dispatch: 64 MiB binds, with no smaller universal ingress cap (MCP/CLI reference). A subsequent provider-stdio invocation must fit 1 MiB; HTTP/direct forwarding adds no smaller bound. |
| `core/routing/dispatch.go:106` | 10000 | 64 MiB | Invocation arguments and action-selected parameter objects are open user JSON. | Finite open helper policy; effective ingress bound depends on path. | CLI/MCP/direct dispatch: 64 MiB binds, with no smaller universal ingress cap (MCP/CLI reference). A subsequent provider-stdio invocation must fit 1 MiB; HTTP/direct forwarding adds no smaller bound. |
| `tools/check-runtime-isolation/probe/main.go:144` | 256 | 4 MiB | Closed baseline identity metadata. | Closed owned DTO; retain the 4 MiB default. | Baseline reader caps input at 16 MiB via LimitReader and length check (main.go:137–141); the tighter 4 MiB helper binds. No ingress cap below 4 MiB. |
| `internal/cli/dispatch_recovery.go:79` | 256 | 4 MiB | Complete shallow authority DTO; no open user values. | Closed owned DTO; retain the 4 MiB default. | Operator evidence file uses uncapped io.ReadAll (dispatch_recovery.go:68–75); 4 MiB helper binds, no smaller ingress bound. |
| `core/executor/event_envelope.go:62` | 10000 | 64 MiB | RunEvent preserves unknown extensions, opaque payload and artifact values. | Finite open helper policy; effective ingress bound depends on path. | In-process RunEventSession.Deliver/FreezeRunEvent and canonicalRunJSON (event_session.go:168; event_envelope.go:114) have no smaller reader bound: 64 MiB binds. If supplied inside a stdio RPC, its enclosing 1 MiB frame binds before event decoding. |
| `core/executor/event_envelope.go:73` | 10000 | 64 MiB | RunEvent preserves unknown extensions, opaque payload and artifact values. | Finite open helper policy; effective ingress bound depends on path. | In-process RunEventSession.Deliver/FreezeRunEvent and canonicalRunJSON (event_session.go:168; event_envelope.go:114) have no smaller reader bound: 64 MiB binds. If supplied inside a stdio RPC, its enclosing 1 MiB frame binds before event decoding. |
| `core/executor/event_envelope.go:123` | 10000 | 64 MiB | RunEvent preserves unknown extensions, opaque payload and artifact values. | Finite open helper policy; effective ingress bound depends on path. | In-process RunEventSession.Deliver/FreezeRunEvent and canonicalRunJSON (event_session.go:168; event_envelope.go:114) have no smaller reader bound: 64 MiB binds. If supplied inside a stdio RPC, its enclosing 1 MiB frame binds before event decoding. |
| `plugins/weft-local/plugin.go:371` | 10000 | 64 MiB | Tool action projection validates original open action-specific params. | Finite open helper policy; effective ingress bound depends on path. | Provider-stdio HandleRequest: 1 MiB frame binds. Direct in-process HandleRequest: 64 MiB binds, no smaller ingress cap; CLI/MCP forwarding to stdio is capped at the later framed hop. |
| `plugins/weft-local/reviewadapter/gate_result.go:25` | 10000 | 64 MiB | Classification of open gate details precedes closed structural decoding. | Finite open helper policy; effective ingress bound depends on path. | Provider result via host stdio: 1 MiB frame binds. HTTP/direct or locally constructed Result.Details: 64 MiB binds, no smaller reader cap (HTTP/direct reference). |
| `plugins/weft-local/reviewadapter/gate_result.go:33` | 256 | 4 MiB | Selected scalar scope string. | Closed owned DTO; retain the 4 MiB default. | Host-stdio details inherit 1 MiB response frame. HTTP/direct/local selected scope: this 4 MiB scalar check binds after the parent 64 MiB details check; no smaller local reader cap. |
| `internal/cli/gate.go:191` | 10000 | 64 MiB | Operator-provided evidence is an open object. | Finite open helper policy; effective ingress bound depends on path. | Inline CLI JSON or uncapped os.ReadFile (gate.go:180–185): 64 MiB helper binds, no smaller repository cap. Subsequent provider stdio must fit 1 MiB; that does not limit this earlier local parse. |
| `plugins/weft-local/internal/paramcontract/runtime.go:38` | 10000 | 64 MiB | Parameter consumption checks validate arbitrary action-specific user params. | Finite open helper policy; effective ingress bound depends on path. | Provider-stdio actions inherit 1 MiB frame; direct HandleRequest/ValidateParamConsumption use 64 MiB with no smaller reader cap. Original action bytes were checked by plugin.go:371 before handler consumption. |
| `plugins/weft-local/internal/review/design_structural_receipt.go:32` | 256 | 4 MiB | Closed complete structural receipt. | Closed owned DTO; retain the 4 MiB default. | Durable evidence: uncapped stored receipt strings or locally constructed receipts; 4 MiB helper binds, no universal prior frame cap. A receipt supplied through stdio additionally inherits its 1 MiB envelope. |
| `plugins/weft-local/internal/review/design_structural.go:91` | 256 | 4 MiB | Closed complete structural result. | Closed owned DTO; retain the 4 MiB default. | Standalone result: host-stdio 1 MiB response binds for remote stdio results. Local/HTTP/direct result details have no smaller reader bound; 4 MiB helper binds (even when the parent result allows 64 MiB). |
| `plugins/weft-local/internal/review/design_evidence.go:22` | 10000 | 64 MiB | Classifier inspects original evidence across kinds before selecting complete structural DTOs. | Finite open helper policy; effective ingress bound depends on path. | Durable evidence selector/migration: stored strings have no capped reader; 64 MiB classifier binds. Structural selection subsequently enforces the complete receipt 4 MiB cap; no universal prior frame bound. |
| `plugins/weft-local/internal/gates/runevidence/payload.go:29` | 32 default / 10000 open | 4 MiB default / 64 MiB open | Wrapper retains closed prerequisite defaults and forwards explicit open workflow-evidence overrides. | Closed DTOs remain 4 MiB; four verified open workflow calls explicitly request 64 MiB. | Mixed wrapper; effective ingress depends on caller: provider-stdio 1 MiB, direct open workflow 64 MiB, closed snapshot 4 MiB, ParsePayload 16 KiB. See all seven caller rows and no-change evidence reference. |

| Runevidence wrapper call | Depth | Bytes | Reason | Effective binding bound by ingress path |
|---|---:|---:|---|---|
| `pluginserver/gate_evidence.go`, validateGateEvidence original object | 10000 | 64 MiB | Open workflow artifact/extensions; same decoder serves in-process callers. | Provider-stdio original request frame binds at 1 MiB; typed in-process workflow input has no smaller ingress cap, so 64 MiB binds (gate_evidence.go:170; bridge_gate_registry.go:50). Selected/reencoded values retain their own 64 MiB check. |
| `pluginserver/gate_evidence.go`, decodeWorkflowGateEvidence original object | 10000 | 64 MiB | Original opaque artifact must pass before context projection. | Provider-stdio original request frame binds at 1 MiB; typed in-process workflow input has no smaller ingress cap, so 64 MiB binds (gate_evidence.go:170; bridge_gate_registry.go:50). Selected/reencoded values retain their own 64 MiB check. |
| `pluginserver/gate_evidence.go`, decodeWorkflowGateEvidence contextJSON | 10000 | 64 MiB | Selected typed input retains opaque artifact data. | Provider-stdio original request frame binds at 1 MiB; typed in-process workflow input has no smaller ingress cap, so 64 MiB binds (gate_evidence.go:170; bridge_gate_registry.go:50). Selected/reencoded values retain their own 64 MiB check. |
| `pluginserver/gate_evidence.go`, workflowGateEvidenceBytes omitted-root map | 10000 | 64 MiB | Typed in-process caller can carry large/deep artifacts without a frame cap. | Provider-stdio original request frame binds at 1 MiB; typed in-process workflow input has no smaller ingress cap, so 64 MiB binds (gate_evidence.go:170; bridge_gate_registry.go:50). Selected/reencoded values retain their own 64 MiB check. |
| `pluginserver/gate_evidence.go`, validateSnapshotJSON wire | 32 | 4 MiB | Closed managed/dirty/result_ref DTO retains prior domain defaults. | Selected snapshot: provider-stdio original frame binds at 1 MiB; direct workflow parent is capped at 64 MiB, then this closed child at 4 MiB. No smaller direct reader bound. |
| `internal/gates/runevidence/payload.go`, ParsePayload | 32 | 4 MiB | Closed version/reason/checks prerequisite payload. | No-change evidence: explicit 16 KiB len preflight binds before this 4 MiB helper on every path, including stdout suffix extraction and structured artifacts. |
| `internal/gates/runevidence/payload.go`, ParseArtifact no_change envelope | 32 | 4 MiB | Closed no_change envelope contains the same owned prerequisite payload. | Structured in-process artifact: 4 MiB envelope helper binds, no smaller reader cap; its no_change child is subsequently capped at 16 KiB. A stdio-carried artifact also inherits the 1 MiB frame. String stdout uses the separate suffix/ParsePayload path. |

The [routed review request](gate-route-envelope.md) uses a closed top-level
decoder with opaque artifact bytes. Gate-specific payload validation remains
with the evaluator. Transport framing and its credential validation retain
their own rules.

## Derived key sets

Addendum (2026-10-18): `KeysOf(reflect.Type)` is the only production helper
that turns a DTO into strict marker names. It reuses `fieldsFor`, the cached
field-selection implementation used by `Decode`; it does not walk JSON tags
again. It follows encoding/json promotion, dominance and ambiguity rules,
including ignored/unexported fields, anonymous embeddings, untagged exported
names and tag options. Pointer layers are unwrapped; nil/nonstruct types panic
as programmer errors. The sorted returned slice belongs to its caller.
`Project` uses this helper for every destination type. The workflow/script
evidence allowed-field maps also use it; their separate tag walker is removed.

Two classifiers consume just one member of a heterogeneous open object. They
select `gatewire.Request.GateName` or
`StructuralDesignReviewResult.ReviewScope` by Go field name and pass that
unchanged `reflect.StructField` through `reflect.StructOf` to `KeysOf`. No JSON
tag is copied or interpreted there, and their existing narrow alias policy is
preserved. Deriving every member of a possible branch DTO would broaden it.

The following table audits all 27 Object/Project sites from the inventory.
Locations identify the original inventory; function/type names below explain
the current ownership. All 14 Project sites already had derived projections;
now all use `KeysOf`. Six Object sites derive their DTO members. Seven Object
sites retain explicit grammar/discriminator sets, with individual reasons.
Object is an open-map validator, not itself an unknown-field allowlist; full
owned gate DTOs still pass through typed `Decode`. Map phases retain presence
checks, configuration defaults, opaque extensions and legacy classification.

| Inventory site | Disposition | Reason |
|---|---|---|
| `plugins/weft-local/reviewadapter/gate_result.go:25` | derived | KeysOf on a reflect.StructOf projection of the existing StructuralDesignReviewResult.ReviewScope StructField. No copied json tag; preserve the heterogeneous-details classifier and its selected-scalar null/type check. |
| `plugins/weft-local/pluginserver/gate_evidence.go:61` | derived (Project) | Project derives scriptRunnerInput via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. Its workflow/script allowed-field maps also use KeysOf. |
| `plugins/weft-local/plugin.go:371` | derived (Project) | Project derives the local action-envelope DTO via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `plugins/weft-local/pluginserver/bridge.go:215` | explicit exception | Action injection across heterogeneous tool payloads: action is a protocol discriminator, not a complete per-operation DTO. |
| `plugins/weft-local/pluginserver/bridge.go:231` | explicit exception | Action-presence classification over the same heterogeneous tool union; action is the protocol discriminator. |
| `internal/config/config.go:919` | derived | Replace the separate key-collection tag walk with KeysOf(value.Type()). Retain fieldwise application onto defaults and ignored-field behavior; do not use fresh whole-config Decode. |
| `internal/plugin/gate_router.go:128` | derived + explicit legacy discriminators | KeysOf(core/result.Result); append the one shared retired pre-envelope discriminator list (disposition/findings/source_sha). Those are refusal-only protocol sentinels, not an accepted DTO. Collision/case validation precedes legacy classification and shared result validation. |
| `internal/plugin/gates_evaluate.go:141` | derived | KeysOf on a reflect.StructOf projection of the existing gateRouteEnvelope.GateName StructField; the original tag is reused untouched. The catalog preflight retains this narrow identity check. The routed review boundary uses the complete shared envelope decoder. |
| `internal/plugin/gates_evaluate.go:180` | derived + existing typed Decode | Promote the existing anonymous catalog DTO to a named private catalogGateResult, embedding core/result.Result plus gate_type. Object markers derive from that exact catalog DTO; both component-specific full typed decodes and semantic presence checks remain. |
| `core/routing/schema.go:73` | explicit exception | Open JSON Schema parser: type is discarded without imposing a typed shape; properties/oneOf and unknown keywords round-trip. rawSchemaRoot is an internal parser result, not a complete JSON-language DTO. |
| `core/routing/schema.go:183` | derived (Project) | Project derives coreschema.SchemaProp via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/routing/schema.go:202` | derived (Project) | Project derives rawSchemaVariant via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/routing/schema.go:218` | derived (Project) | Project derives coreschema.SchemaProp (action) via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/routing/schema.go:239` | derived (Project) | Project derives coreschema.SchemaProp (branch property) via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/routing/schema.go:306` | derived (Project) | Project derives coreschema.SchemaProp (existing property) via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/routing/dispatch.go:106` | explicit exception | Action selection over caller-owned operation-specific argument objects; no single complete argument DTO. |
| `core/schema/schema.go:232` | derived (Project) | Project derives schemaRoot via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/schema/schema.go:245` | derived (Project) | Project derives schemaVariant via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/schema/schema.go:255` | derived (Project) | Project derives SchemaProp (action) via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/schema/schema.go:302` | derived (Project) | Project derives SchemaProp (parameter) via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `core/schema/schema.go:341` | explicit exception | Open JSON Schema root language keywords oneOf/properties/required/type; no complete DTO for arbitrary schemas. |
| `core/schema/schema.go:355` | explicit exception | Open property-schema language keyword probe type/const/description/enum before tolerant branch recovery; arbitrary extensions remain data. |
| `core/schema/schema.go:373` | explicit exception | Open oneOf branch language keywords properties/required; no complete DTO for arbitrary schema keywords. |
| `core/executor/event_envelope.go:62` | derived | KeysOf(runEventWire). Also derive MarshalJSON reserved names and UnmarshalJSON extension removal from the same keys. Retain the separate protocol-required subset and raw extension preservation. |
| `core/executor/event_envelope.go:73` | derived (Project) | Project derives runEventWire via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `internal/daemon/daemonproto/run_contract.go:103` | derived (Project) | Project derives the local enqueue-facts DTO via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |
| `internal/daemon/daemonproto/run_contract.go:117` | derived (Project) | Project derives the local execution-timeout DTO via KeysOf and retains all limits and opaque extensions; closed Decode would reject intentional open input. |

The gate-router row has one additional explicit exception:
`preEnvelopeCloudKeys` contains the retired `disposition`, `findings` and
`source_sha` discriminator names. The same single list drives the refusal-only
legacy detector. There is no accepted host DTO for that retired rich-root
shape; neutral envelope members derive from `core/result.Result`. This exception
does not admit legacy responses. Event version-one required-key checks are a
separate semantic presence contract; reserved and consumed member sets derive
from `runEventWire` so new DTO members cannot become opaque extensions.

`specs/gate/openapi.yaml`'s `Result` describes the rich plugin `ReviewResult`
inside neutral `details`. The [plugin gate evaluation contract](../../specs/plugin/http-transport.md#same-gate-evaluation-stdio-vs-http)
describes the outer result's identity and required fields. The OpenAPI parity
guard covers the rich payload.

Correction (2026-10-18): exact Result spec parity replaces the optional-extension
allowlist. The extended `openapi_parity_test.go` uses one guard mechanism with
exact property and requiredness checks. `TestOpenAPIParity/Result` requires identical property names
in both directions and requiredness equal to a JSON tag without `omitempty`.
This is serialization requiredness, not decode-time presence enforcement; the
guard does not compare type shapes or descriptions. All seven optional review
extensions are declared in Result.properties, with none added to Result.required.
Their nested dimension, concern and usage objects describe the Go DTO shapes.

`TestOpenAPIParity/Finding` also checks both directions for properties and
serialization requiredness. Findings use flat optional `file` and `line`.
`recommendation` is an optional string, and existing local outputs preserve
their empty recommendation keys. The producer tests exercise the published
severity, action-class and source enums.

`TestOpenAPIResultDispositions` also compares the referenced disposition enum
with the canonical Go constants and checks serialized approved, rejected and
unable-to-evaluate results from `Pipeline.Run`. It pins the required non-null
findings array. This is a focused enum/array check, not full schema validation.
ReviewResult's value marshaler emits an empty array for nil findings from any
constructor, decoder or copy without mutating its caller. The pipeline and the
canonical FromCoreResult decoder also initialize their returned slices. Raw
JSON decoding otherwise keeps its existing missing/null semantics; separate
structural receipts and authority evidence are unchanged.

`TestGateResponseKeyDrift` extends the actual neutral DTO in a
test type and exercises the production marker-set function: its new member must
appear and its wrong-case alias must be refused. Replacing the derived set with
the previous hand list is a killed mutation. Canonical unknown input alone
would not prove this guard because Object intentionally leaves unknown data open.

## Closed boundaries and producers

| Boundary | Producer and complete payload |
|---|---|
| Execution credentials | `core/plugin/execution_credential.go` explicit request/response encoders; the response uses the private token wire DTO. Diagnostics remain redacted. |
| Managed worktree record | `writeWorktreeRecord` in `core/executor/workspace_worktree_record.go`; version selection validates original bytes before choosing the complete versioned DTO. Durable v1/v2 records retain their explicit schemas. |
| Ad hoc coordination | `internal/daemon/taskcoord/adapter.go` and `adhoclease.NewOperation`; task service/storage receipt writers. Full intents, authenticated operation payloads and receipts are decoded before digest/equality checks. |
| Ad hoc local operation/receipt | `internal/daemon/adhoclease/operations.go` constructors and receipt writer; original bytes are checked even inside raw operation values. |
| Runtime owner record | `RegisterOwner` in `internal/worker/runtimepath/owner.go`; bounded private file and identity checks remain. |
| Gate evidence | Worker `WorkflowGateInput`, plugin gate callers and structured no-change producers; workflow/script input projections use their own complete shapes. |
| Script JSONL findings | Script producers emit the full finding DTO including the embedded violation; each bounded line is one value. |
| Dispatch recovery | The operator evidence file contains the full `admissionstore.RecoveryEvidence`; invalid input is refused before journal completion. |
| Runtime isolation baseline | Probe baseline encoder writes `baseline`; verify reads a bounded complete value. |
| Budget measurement/ledger | The budget collector and ledger writer use `Measurement` and `Ledger`, including all nested observation and budget types. |
| Daemon params | `daemonproto.DecodeParams` covers worker, retry, prompt, cost, lifecycle, workflow, dispatch and scheduler bridge DTOs. Absent/null no-argument behavior is explicit; ignored no-argument handlers are not newly closed schemas. |
| Catalog gate result | Bundled `bridge_gate_wire.go` emits `passed`, `gate_name`, `gate_type`, `violations`. The complete catalog DTO also permits neutral `reason` and `details`, then projects to `core/result.Result`. Review uses the neutral envelope alone. |
| Structural evidence | `internal/service/review_results.go` writes complete receipts; structural gate results carry the separate standalone result shape. Both use the same semantic validator after their own full decode. |

Daemon senders were swept by DTO name, `Marshal`/`Encode`, route method and every
`decodeWorkerParams` call, followed by raw literals, maps and test helpers. The
production senders are host worker backends and renewal/operator clients;
`core/worker` supplies typed arguments; prompt composition and MCP component
clients; pluginruntime dispatch, precondition, workflow, task-create and
provenance clients; and scheduler/lifecycle clients. Routing helpers marshal
these DTOs without injecting extra fields. Gate evaluation previously added
`TaskID` and `GateName`: those aliases are removed from its encoder and refused
on input. Mutation admission first decodes the complete operation-specific DTO,
then extracts authority fields. It cannot decode a union-shaped partial header.

Test producers are part of this contract. Worker decoder, characterization,
wire-pin and registered-ingress fixtures use operation-specific positive shapes.
Legacy aliases, union shapes and extras are negative upgrade tests. SQLite
selector fixtures contain complete receipts; storage-only byte round-trip tests
may deliberately retain incomplete evidence. Malicious original-byte tests
bypass map-normalizing harness helpers.

The negotiated stdio `execution_credential` extension is a closed object with
exact `task_id` and `token` members. A frame using the extension rejects folded
aliases, duplicate keys, null members, unknown fields and trailing values.
Diagnostics are fixed and omit the frame, paths into it and parser causes.
Ordinary frames retain the base envelope's compatibility behavior.

## Differential audit

The repeatable sweep follows each payload through all readers, not only its
producer: search the type, method and serialized field names; inspect each
`Unmarshal`, `Decode`, raw-map peek, partial header, classifier, selector and
latest lookup; then inspect tests and fixtures constructing the same bytes.
The following is the disposition of the exact-key map inventory and its readers.
Paths under the bundled plugin are relative to `plugins/weft-local/`.

| Site | Disposition and code evidence |
|---|---|
| `core/routing/dispatch.go` | Closed invocation decode; original arguments validated before exact action selection. |
| `internal/plugin/tools_handler.go` | The parallel invocation envelope uses the same complete strict boundary before lookup. |
| `core/routing/schema.go` | Open schema root and per-branch/property projections validate originals and reject aliases of consumed keywords. Extra schema keywords remain open. |
| `core/schema/schema.go` | Same exact projections for root, variant and `SchemaProp`; property names remain arbitrary data. |
| `core/executor/event_envelope.go` | Original open envelope validation, exact reserved fields, closed wire projection, preserved extensions, and validation before canonicalization. Reserved extension aliases are refused during encoding. |
| `core/executor/event_session.go` | No independent differential: the stage-visit map is populated after typed marshaling and passes through frozen event validation. Opaque legacy payload schemas remain owned separately. |
| `internal/plugin/gates_evaluate.go` | Exact required disposition, nonempty binding-name echo, and complete catalog/review DTO decode. Original evidence is checked before gate-name injection. |
| `internal/plugin/gate_router.go` | Original response validation precedes legacy-envelope classification. Canonical responses use the shared strict decoder, including binding-name echo. Details stay open and recursively validated. |
| `internal/cli/gate.go` | Original input validated as one non-null object before transport. |
| `pluginserver/bridge.go` | Complete invocation schema; action injection validates original input before rewriting it. |
| `plugin.go`, `required_fields.go` | Direct in-process entry validates original bytes and exact-selects action before required-field map checks and typed handler consumption. |
| `pluginserver/gate_evidence.go` | Original recursive validation, exact workflow/extension membership, separate complete input projections, and a closed snapshot presence DTO. |
| `handlers_design_attest.go` | Findings array validated before map inspection, then each complete finding decoded strictly. |
| `internal/designapproval/approval.go` | Exact validated evidence-kind classification; `validateAttestation` independently uses the complete structural receipt decoder. |
| `internal/review/design_structural_receipt.go` | Complete receipt decoder, distinct from standalone structural result; shared semantic checks use the original presence map. |
| `internal/review/design_structural.go` | Complete standalone structural result decoder; original-byte evidence-kind classifier is shared with authority readers. |
| `internal/storage/sqlite/design_attestations.go` | Every examined nonempty candidate is validated before selection. Structural candidates require a complete receipt before metadata matching or skipping. Invalid newer evidence returns `DesignEvidenceError`; it cannot fall back to an older pass. |
| `internal/service/design_attestations.go` | Typed selector failures become `structural_receipt_invalid` before transaction writes. A valid newer negative remains the latest attempt. |
| `internal/storage/sqlite/schema_migrations_v57_v58.go` | Legacy eligibility classifies validated originals; malformed or aliased kind cannot become legacy eligibility or older-row fallback. No schema/backfill policy change. |
| `reviewadapter/gate_result.go` | Original details and exact review scope validated before choosing standalone structural decoding or generic mapping; errors cannot become generic approval. |
| `handlers_design.go`, `handlers_design_approval.go` | Structural readbacks use the full receipt decoder; valid negative evidence can still be displayed. |
| `internal/paramcontract/runtime.go` | Original collision validation precedes exact dotted-field consumption checks. |
| `internal/workspacescope/echo.go` | No differential: exact map extraction only; no competing struct authority view. |
| Host `internal/config/config.go` | Open root preserves plugin/auth/daemon namespaces; supplied host fields are exact-selected and decoded individually onto defaults. Raw merge parsing also validates originals. |
| Host `internal/authconfig/snapshot.go` | No differential: `auth.*` extraction uses exact map keys and string values, with no competing folded struct view. |
| Host `internal/daemon/config.go` | No differential: exact top-level executor selection then one typed fragment, without a competing exact nested authority view. YAML is a separate contract. |
| Host `internal/install/jsonconfig.go` | No differential: third-party configuration is edited as maps; newly constructed typed server entries are converted to maps, not competing views of incoming bytes. |
| `daemonproto/run_contract.go` | Complete contract union DTO uses shared decoding. Enqueue's opaque request and contract timeout use validated exact projections, preserving other request fields. |
| `pluginserver/bridge_workflow_state.go` | Complete operation decode precedes exact `from` presence/null selection. |

The strict JSON rollout initially preserved the router's acceptance of a
different name and substitution for an empty name (2026-10-18 correction).
KB `d3f08e88` supersedes that exception. Both paths now require the provider
to echo the requested binding in `gate_name`.

The selector regression persists an older passing receipt and a newer failed
receipt with conflicting `kind`/`Kind`, then calls `Attest` naming the older row.
The refusal must leave all persisted tables unchanged. Separate persisted-reader
regressions cover conflicting content-evaluation and transition fields through
attestation validation, without relying on kind classification first.

## Resource bounds and custom representations

The structural and typed walks keep path segments and render a full diagnostic
path only on refusal. A successful structural scan therefore allocates in
proportion to the input, rather than copying every ancestor path at each level.
The typed schema walk uses one parsed JSON tree, rather than decoding every
remaining subtree into new RawMessage copies. Final assignment still uses the
standard library in a fresh destination to retain conversion and custom-method
semantics. `TestRecursiveDecodeAllocation` bounds the full typed path using a
recursive map, while `TestDeepValidationAllocation` bounds the structural walk with
long keys; `TestLazyErrorPaths` retains object and array diagnostic locations.

A non-struct type implementing `json.Unmarshaler` or `encoding.TextUnmarshaler`
is refused with `custom_representation` before invoking its method, including
for null and nested values. Its underlying slice, map or scalar type cannot
describe an alternate object representation. Decode a complete wire DTO and
adapt explicitly instead. `json.RawMessage` is the deliberate opaque exception:
its contents have already passed recursive collision validation. Struct methods
remain subject to the declared object fields; scalar struct representations
such as `time.Time` retain their existing conversion semantics. Array input to
a custom struct decoder is refused before invoking its method; use an explicit
complete array DTO and adapt it instead. `TestCustomStructArrayRepresentation`
covers refusal, zero invocations, and the explicit array/scalar controls.

The custom-method audit uses `rg 'func .*Unmarshal(JSON|Text)' --glob '*.go'`,
then follows each receiver's references into every strict destination and its
field types, including aliases used by `Project`. Repeat the strict-site list
with `rg 'jsonstrict\.' --glob '*.go'`, excluding tests only for the production
pass. The in-tree receiver inventory is:

| Receiver | Strict reach and treatment |
|---|---|
| `executor.RunEvent` | Explicit open adapter: `UnmarshalJSON` validates original bytes with `Object`, then `Project` decodes the method-free `runEventWire`; extensions stay raw. |
| `worker.Credential` | Worker credential responses use the ordinary response decoders in `daemonproto/worker.go`; not a strict request destination. No new bypass or compatibility promise is introduced for those responses. |
| `daemonproto.WorkerMintCredentialResult`, `WorkerRefreshResult`, `WorkerRefreshStoredResult`, `WorkerDeriveRootCredentialResult` | Response-only custom decoders; `worker_decode.go` applies strict `DecodeParams` to request DTOs, not these result receivers. |
| `plugin.ComponentMap` | Manifest-only ordered object decoder (`manifest_json.go`); not a destination of the strict host config decoder, whose plugin values are `PluginConfig` maps. |
| `gate.TypedContract` | Standalone alias decoder with no production references outside its definition; if passed to `Decode`, its declared struct fields are checked before its method. |
| weft-local `labelList` | Release handler request field, decoded by ordinary `json.Unmarshal` after the generated parameter contract; not a strict typed destination. The outer invocation uses an open projection, not decoding the handler DTO. |
| embedded storage `designUpdateBody`, `taskUpdateBody` | Storage handler request DTOs use their own ordinary decoder; not strict destinations. |
| `json.RawMessage` (standard library) | Explicit opaque exception, structurally checked recursively before copying bytes. |
| `time.Time` (standard library JSON/text methods) | Reached in worktree records, admission/operation and receipt DTOs. String conversion remains supported; object input cannot bypass the struct field check. Compared persisted timestamps still use `core/timefmt`. |

No production in-tree `UnmarshalText` receiver was found. Text-normalizing map
keys remain refused separately. Test-only custom struct methods are checked
against declared fields; named slice, map, scalar and text methods are exercised
by `TestUnsupportedCustomRepresentations`, which also verifies zero invocations.

## Strict refusal propagation

Protocol adapters retain `error_kind=strict_json_upgrade_required` and `rule`.
Lifecycle decoding keeps that rule only, with no path. Ad hoc reference decoding
also carries the strict rule and value-free JSON path in the
`adhoc_reference_invalid` refusal details, but only for a failure decoding
`operation.command`, and the path is relative to that command; a failure
decoding the outer envelope (operation fields, reference, claims or signature)
stays a bare refusal with no rule and no path. Because the command is decoded
before the signature is checked, an unsigned caller's unknown command key is
echoed back to that same caller. Provider redaction forwards `rule` and `path`
only for `adhoc_reference_invalid`, only when the rule is one jsonstrict can
emit and the path is a well-formed, length-bounded jsonstrict path, and drops
every other detail, value, token and signature. Signature and scope failures
keep their own kinds and carry no strict detail. The registered legacy
`tools.handle` route uses `bridgeError`, as do strict
errors wrapped by the gate evidence boundary. Credential diagnostics retain the
rule while redacting key paths and values. The CLI credential provider adapter
also preserves known rule constants through route and response errors and wrapped
strict config-resolution errors; arbitrary
provider rules become `provider_refusal`, and other details remain redacted.
Ad hoc decoding, both enqueue
projections, CLI evidence and attestation findings parsing retain the rule too.
Domain failures such as missing evidence, non-null prerequisites, unconsumed
parameters and invalid finding semantics keep their domain classifications.

The adapter audit follows each strict call's returned error through wrapping,
`ProtocolError` construction and serialization. The common typed-handler error mapper also recognizes wrapped strict errors
before its generic domain mapping; a full receipt decoder failure therefore
retains upgrade metadata through a registered handler. Existing host tool, routing,
gate-result, plugin invocation and `DecodeParams` adapters already preserve both
fields. File/storage readers retain typed errors through `%w` or return them
directly. `registerHandler`'s parameter contract sees bytes already validated by
`HandleRequest`'s original-byte projection, so its syntax/collision branch cannot
drop a strict refusal at that ingress. Selector/service domain errors retain
their intentional `structural_receipt_invalid` contract and wrapped cause.
Serialized tests exercise the registered tools and gate handlers rather than
only calling the conversion helper.

| Error adapter fixed by the propagation audit | Metadata retained |
|---|---|
| `pluginserver/bridge.go`, registered `tools.handle` | `bridgeError` maps strict kind and rule. |
| `pluginserver/gate_evidence.go`, `malformedGateEvidence` | Wrapped strict errors use `bridgeError`; domain evidence errors keep their kind. |
| `core/plugin/execution_credential.go`, `strictCredentialJSON` | Fixed redacted upgrade message plus kind and rule. |
| `core/plugin/daemonproto/task_adhoc_decode.go`, `DecodeClosed` | Rule added to the upgrade refusal; ad hoc command refusals carry the rule and command-relative path, while envelope refusals stay bare. |
| `internal/daemon/daemonproto/run_contract.go`, both enqueue projections | Rule added for request and contract projection refusals. |
| `internal/cli/gate.go`, evidence decode | Rule retained in the command error envelope. |
| weft-local `handlers_design_attest.go`, `decodeAttestationFindings` | Strict parse/decode errors retain kind and rule; finding semantics keep domain errors. |
| weft-local `plugin.go`, `mapError` via `protocolizeError` | Wrapped strict errors survive generic typed-handler mapping. Existing protocol errors retain precedence. |
| `internal/cli/auth_exec.go`, `safeExecutionCredentialProviderError` | Raw config errors and provider route/response errors share the redacted upgrade policy. |
