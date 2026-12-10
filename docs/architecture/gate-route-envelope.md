# Routed gate request envelope

The host sends one request shape to the selected `review` component's
`evaluate` method. Stdio carries the object in `Request.Params` through
`core/plugin/transport`. HTTP sends that object as the body of
`POST /review/evaluate`. Both sides use
[`core/plugin/gatewire.DecodeRequest`](../../core/plugin/gatewire/request.go).
The host validates the request and binding before routing. Providers decode
before selecting an evaluator or starting a session.

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `gate_name` | Nonblank string | Required | Exact requested binding. The result echoes it unchanged. |
| `type` | Nonblank string | Required | Provider selector. The host defaults it to the binding name. |
| `review_kind` | Nonblank string without surrounding whitespace | Required for a declared review selector | Exact provider-declared scope. Omit for non-review selectors. |
| `project_data` | JSON value | Required | Opaque artifact. A request without evidence carries `null`. |
| `root` | String | Optional | Routing root hint. The host omits an empty hint. The provider admits or refuses access to the root. |
| `focus` | String | Optional | Session scope hint. The host omits an empty hint. |
| `disputes` | Array of one to four [GateDispute objects](../../specs/gate/openapi.yaml#L143) | Optional | Submissions about findings from the preceding rejection. The host omits an empty list. |

The decoder requires one JSON object with exact, unique member names. It
refuses unknown fields, including the former `input` key, and rejects omitted
required fields, malformed values and explicit nulls for optional members.
Refusals use `INVALID_PARAMS`. Transport limits still apply. The decoder
accepts unframed params up to the open JSON limit of 64 MiB.

The evaluator owns the schema within `project_data`. An object, array, string,
number, boolean or explicit null is valid in the envelope. The decoder retains
the raw value for the evaluator and does not case-fold or rewrite its fields.
For inline code review, the canonical builder supplies the bytes the evaluator
fingerprints. Routing metadata and disputes sit outside that fingerprint.
Managed and design evaluators also read their evidence from the extracted
payload, including wrapped workflow context or a bare design receipt when
supported by the evaluator.

Disputes carry a string claim and a reference of the form
`<evaluation-id>/<one-based-index>`. Each has one to four evidence references
with a path and a positive line number. An optional inclusive end line spans
at most 100 lines. Paths are workspace-relative or absolute with a dependency
pin containing an ID, revision and relative path. Claim, path, dependency ID
and revision limits are 1024, 512, 256 and 256 bytes respectively. The runner
checks the finding reference against the preceding rejection. Receipt alone
confers no approval and never withdraws a finding.

The selected owner's `components.review.config.review_kind_by_type` classifies
each effective `type` the provider serves on this method. Each entry is an exact,
case-sensitive selector mapped to a one-element list containing its required kind,
or an empty list for a non-review evaluator. Publish entries for accepted selector
aliases as well. The host refuses an unclassified selector or conflicting rules
for the binding name and effective type. It checks that the required kind is
present and exact before sending. Providers own kind semantics and validate them
at ingress. The [SDLC reference profile](../../sdlc-contract/review-kind-profile.json)
uses `change` for work under review and reserves `release` for release-scoped
code review. Release-scoped code review uses the provider tool path.

Workflow, ad hoc, and inline host producers derive the value from the selected
owner's declaration. For `weft gate run --surface review`, supply a review request object as
evidence. The positional binding supplies `gate_name` and defaults an omitted
`type`. A supplied `gate_name` must match the positional binding. The operator
supplies `project_data`, using `null` for a probe without evidence, and the exact
`review_kind` when the selected type is a review.

The bundled weft-local server serves catalog `gates.evaluate` with
`evidence_json` and a separate `code.review` tool. Weft-local supplies artifacts
to routed review evaluation through the host and does not register a
`review.evaluate` handler. The HTTP gate API's [GateRequest](../../specs/gate/openapi.yaml#L110)
uses `artifact` and `gate_config` for its own request body.

## Wire fixtures

This code-review request supplies the `change` kind. The optional hints and
disputes are omitted.

```json
{
  "gate_name": "code_review",
  "type": "code",
  "review_kind": "change",
  "project_data": {"file_content": "package example\n", "file_path": "example.go"}
}
```

A request for the non-review `static` evaluator omits `review_kind`.

```json
{
  "gate_name": "static",
  "type": "static",
  "project_data": null
}
```

The [inline code-review request](../../core/plugin/gatewire/testdata/code-review.json)
and [neutral workflow request](../../core/plugin/gatewire/testdata/neutral.json)
exercise the same seven keys with different artifacts. The
[static request](../../core/plugin/gatewire/testdata/static.json) omits the kind.
The shared decoder checks all three fixtures. Host capture tests pin the sent
keys, artifact bytes, dispute delivery and selected-owner declaration readback.

## Coordinated rollout with review providers

The coordinator schedules a fenced cutover and holds or drains review traffic,
including long-lived workers. Activate the provider build that accepts the field
and declares its selector rules first. Verify the declaration readback and
conformance fixtures before activating the host that sends the field. Restore
review traffic after observing the expected scopes from the new host. The provider
can then require the field on applicable routes. Roll back the pair together if
the cutover fails.

Send the verified combined host commit, the resolved core module pin, any
matching host and SDLC module pins used by the provider, and the fixtures to
the coordinator.
