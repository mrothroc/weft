# Guarded enqueue acceptance through public codecs

`Run` exercises retained receipt identity, reservation ownership, fencing, replay,
namespace checks and lifecycle ingress. Its `Fixture.Accept` callback returns a
receipt; that alone does not prove the full guarded enqueue envelope or response.
A guarded enqueue provider must run the following additional acceptance cases
through its real `enqueue` ingress. All declarations and codecs below are imported
from `wefthq.dev/weft/core/plugin/daemonproto`; no host-private import or copied DTO
is needed. Transport framing belongs to `core/plugin/transport`.

## Adapter for the existing receipt suite

A provider can implement `Fixture.Accept` by mapping its `Acceptance` argument to
`daemonproto.EnqueueParams`, using the provider's negotiated durable dedup namespace and
available executor inventory:

```go
result, err := conformancetest.CheckGuardedEnqueueAcceptance(ctx, raw, invoke)
if err != nil {
    t.Fatal(err)
}
// For Fixture.Accept, return *result.LifecycleReceipt after the successful check.
```

`raw` is the marshaled `EnqueueParams`: set `RunContractVersion`,
`LifecycleBinding`, `LifecycleHandle`, `AcceptanceEffectID`, `RequestDigest`,
`SessionOwnershipToken`, `Request`, `AvailableExecutors`, and
`ExpectedDedupNamespaceID` from the acceptance and provider configuration. `invoke` has the same signature as
`Fixture.Invoke` and must reach the provider's real `enqueue` ingress. The helper
validates the original request, submits those unchanged bytes with `MethodEnqueue`,
and decodes the complete acknowledgment with `DecodeGuardedEnqueueResult`.
It returns provider errors unchanged and does not grant authority or count effects.
It is opt-in: `Run` and existing fixture obligations are unchanged.

The dedup namespace is negotiated by `run_contract`, decoded
with `DecodeRunContractResult`; it is distinct from the lifecycle provider
namespace in `Acceptance.ExpectedProviderNamespace`. Do not substitute one for the
other. `BuildAcceptanceRequest` must supply the complete provider request, including
admission identity, a dispatched pool admission, required engine, task spec, project
root label and execution timeout/contract. The request remains owner-defined and
open; hash the complete original request with `DispatchRequestDigest`.

This adapter makes the existing lost-reply replay, stale-handle and effect-conflict
cases traverse the exported guarded codecs. It does not replace independent
provider tests of persistence and fencing.

## Additional provider cases

Run each case with a fresh fixture and check storage/effect counts after refusal:

| Case | Required observation |
| --- | --- |
| Valid acceptance and identical replay | Decode the entire response with `DecodeGuardedEnqueueResult`; identical retained receipt and exactly one admission. |
| Wrong namespace echo | `DecodeEnqueueResultForNamespace` and guarded result decoding refuse missing/different negotiated namespace. |
| Foreign acceptance identity | Guarded result decoding refuses changed binding, effect ID, digest, run admission or future applied generation. |
| Unknown envelope/authority field | Params and guarded result decoding return `*transport.ProtocolError`, `INVALID_PARAMS`, kind `strict_json_upgrade_required`, rule `unknown_field`. |
| Unknown namespace-result field | Both base and namespace result decoders return the same typed strict refusal. |
| Open request extension | Additional owner-defined request data remains accepted; changing that data changes `DispatchRequestDigest`. |
| Actual retired dispatch methods | Valid `task_reopen_for_redispatch` and `task_restore_escalated` requests return `METHOD_NOT_SUPPORTED`, kind `provider_lifecycle_receipts_required`, and `replacement_method: dispatch_lifecycle_apply`. |
| Malformed retired request | Unknown fields are refused with `INVALID_PARAMS`/`strict_json_upgrade_required` before the retirement refusal. |
| Routed retirement error | `DecodeDaemonResponse` preserves the original protocol error and its details. |

The public decoders implement the typed unknown-field and retired-method refusals
above. The existing `Run` synthetic `retired-mutation` probe only checks for an error
and cannot substitute for the actual-method typed-error cases.

`TestCheckGuardedEnqueueAcceptance` exercises the opt-in helper against
`testdata/guarded_enqueue.json`, an independent complete envelope/receipt vector.
Its negative cases cover unknown request/result fields, a foreign namespace, a
foreign receipt and propagation of a provider refusal. These are codec and adapter
checks; real provider persistence, fencing and replay still require provider tests.

Providers should execute this adapter and these cases in a standalone module with
only a core dependency. The existing `TestExternalProvider` runs receipt conformance
against an offline temporary core copy; it does not yet assert execution of these
additional guarded enqueue cases. Negative controls should deliberately accept an
unknown field, omit a namespace echo or accept a retired method and prove that the
corresponding provider case fails.
