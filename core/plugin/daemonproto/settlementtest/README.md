# Settlement provider conformance

Call `settlementtest.Run(t, factory)` against the provider's real protocol dispatcher and native persistence. Each factory call supplies an isolated authority with one target pending decision and at least one unrelated task's pending decision. Embed the existing `conformancetest.Fixture`: its acceptance builder/callback must use the provider's normal guarded admission boundary. Do not synthesize acceptance receipts in the runner.

`Restart` reopens durable provider state, `ManualAnswer` attempts an authorized competing answer, `AddNext` creates a different pending decision for the same task, and `Terminalize` closes the accepted execution through the provider's supported boundary. These are required callbacks. A driver maps its documented manual-writer conflict to the protocol's `session_reserved` kind. `Rotate`, when supplied, invokes supported snapshot replacement or compaction. If no maintenance trigger is externally observable, C18 explicitly reports that coverage was not exercised; receipt retention remains mandatory. No maintenance method is added to the production protocol.

The provider must implement the public settlement backend, strict typed ingress, lifecycle v1, and guarded acceptance. Reservation must atomically acquire the captured pending revision's exclusive consumption claim with session ownership. Every competing answer/edit/delete/import writer must honor that claim. Acceptance makes it irreversible. Settlement commits the resolution, required provider audit, consumption and immutable receipt in one native transaction. There is no ordinary-answer-plus-host-ack alternative. Authentication and authorization remain necessary: a namespace, binding, root or token in JSON is not by itself authentication.

The oracle observes receipt identity, recomputed command digest, correlated acceptance and pending inventory. It never counts private mutations, inspects documents/tables, or guesses an internal commit point. The host's actual journal transactions and dispatch outcomes are tested separately. Only the native-provider subprocess e2e asserts the fixture's physical resolution count.

## Executable cases and crash matrix trace

Matrix labels refer to the approved settlement design: T1–T11 are acceptance/intent/Apply/Read/journal-ack/epoch cuts; D0–D3 are no acceptance, acceptance, resolve intent, and acknowledged receipt; PRE1–PRE7 cover reservation/publication/cleanup; X1–X6 cover competing epochs/consumers/manual writers/rejection/later work/recovery.

For each successful case, ONE means one exact settlement receipt with the original effect ID, digest and command, original UTC timestamp/new revision/applied generation, accepted lifecycle evidence, and absence of the captured decision from the quiescent pending inventory. Replays preserve the whole receipt. ZERO means no settlement receipt and the target still pending. Neither is a private physical-update count. Conflicts and fencing return the inherited typed error kinds; malformed wire input returns `INVALID_PARAMS` / `strict_json_upgrade_required`.

| Case | Provider durable precondition / host analogue | Boundary cut and sequence | Oracle / matrix trace |
| --- | --- | --- | --- |
| C01 | Pending target, no reservation / D0 | Validate real complete contract; omit/null each response field, mutate markers; malformed requests | Complete contract succeeds, malformed variants refuse without consuming target; PRE1, T11 |
| C02 | Target plus unrelated task pending / D0 | Task/all/empty inventory; foreign namespace | Exact echoes/filter, complete list, explicit empty array, typed namespace refusal; PRE1 |
| C03, C03b | Pending, unclaimed / no accepted fact | Reserve → Open → reopen → real guarded acceptance → Apply → Read; repeat with Unicode command | ONE, including exact Unicode/escaping digest; PRE1–5, T1–8 |
| C04 | Accepted and settled / D3 | Duplicate Apply, durable restart, fresh Open, duplicate Apply/Read | Original receipt field-for-field; T9–10, X1 |
| C05 | Accepted, no resolution / D1 or D2 | Do not send; restart; pre-cancel Apply; Read; exact retry | ZERO before retry, ONE afterward; T3–5 |
| C06 | Accepted, retained exact command / D2 | Discard a real successful Apply reply, restart, fresh Open/Read/Apply | Recover exact receipt, ONE; T6–8 |
| C07, C07b | Settled / D2 or D3 | Changed command/digest/effect; reuse effect across candidates | Conflict or strict refusal, unchanged receipt; T6, T9 |
| C08 | Settled with unrelated task / D2 | Change each binding coordinate and recompute digest under original handle | Fenced, original receipt unchanged; T11, X2 |
| C09, C09b | Accepted before/after effect / D2 | New epoch before stale Apply/Read/Open; foreign namespace; current retry | Stale authority fenced before replay, namespace refused, ONE via current handle; T5, T10–11, X1 |
| C10, C10b | Open or fully rejected / D0 | Resolve before acceptance or after rejection; accepted positive control | Conflict and ZERO; accepted control ONE; T1–2, PRE7 |
| C11 | Reserved, then accepted / D0–D2 | Competing reservation under another preparation/root alias, before/after terminalization | Loser `session_reserved`, winner ONE; PRE2/7, X2 |
| C12, C12b | Unclaimed or reserved / D0 | Manual answer before Reserve, then reverse order in fresh fixture | Stale Reserve conflict; reserved writer conflict; winner ONE; PRE1–2, X3 |
| C13 | Reserved/unaccepted / D0 | Release replay; replacement reservation; reopen/seal/restore/abandon | Stable release, rejected phase, decision still pending; PRE1–7, X4 |
| C14 | Accepted/unsettled / D2 | Terminalize, durable restart, historical Open, Apply | ONE without reusing an execution session; T6/10, X5 |
| C15 | Accepted old decision and newer pending decision / D2 | AddNext before old Apply; ordered inventory/Read | ONE for old ID; newer ID remains pending; X5 |
| C16 | Accepted then settled / D2 | Concurrent Read/Apply; repeated post-success Read; restart/new epoch | Coherent accepted+[] or accepted+[original receipt], then ONE; T5–8 |
| C17 | Pending, no claim / D0 | Omit required reservation metadata; stale revision | Strict or lifecycle-conflict refusal; PRE1–2, T11 |
| C18, C18b | Accepted history, with/without receipt / lagging D2 | Newer accepted/settled traffic; supported Rotate → restart → fresh Open; Read/replay or first Apply | Retain original namespace, acceptance and receipt; unresolved arm settles once; T6/8/10, X1/5 |

The reusable runner does not certify provider-specific access-control policy, every manual writer, queue/task deletion policy, arbitrary concurrent process termination, or every storage maintenance operation. Providers must extend their parity driver for those supported boundaries and record the actual operation exercised. A canceled request is not proof an internal transaction rolled back. After any interrupted in-flight call, durable Read must show one complete outcome (ZERO or ONE), and exact retry must converge to ONE. No provider may expose a resolution-without-receipt or receipt-without-acceptance state.

Host tests cover dropped Apply/Read responses, intent persistence, current epoch/recovery fencing, rollback of evidence plus acknowledgement, same-key redispatch and unavailable-provider refusal. The subprocess e2e traverses the MCP handler and actual stdio transport into the durable native document fake, loses an Apply response, rotates/restarts the provider, recreates the host tool and replays the original occurrence. It is an admission/settlement proof, not an engine-execution or full host-boot proof.

## Lagging hosts and storage maintenance

There is no host acknowledgement watermark or receipt-GC method. Under an unchanged namespace, compaction, snapshot rotation, deployment/failover, task deletion and queue pruning must retain historical acceptance, consumption and settlement evidence for the authority's lifetime. Physical relocation does not authorize changing the namespace. A genuinely different authority refuses the old namespace; it must not recreate an old resolution. C18 exercises the maintenance trigger actually supplied, and C18b proves unresolved accepted consumption also survives it. A remote parity driver should additionally advance newer histories while a disconnected host still references an older unacknowledged receipt, then run each supported maintenance operation.
