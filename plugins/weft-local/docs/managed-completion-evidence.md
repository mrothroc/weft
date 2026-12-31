# Managed Completion Evidence in weft-local

Use this contract when the run supports managed evidence carriage and the selected
completion gates declare `run-evidence:no-change-v1`. The weft-local validators
listed below accept this format. A passing build or a current generated region
alone does not establish that the run produced work.

<!-- weft:generated id=run-evidence-doc -->

### Managed run production evidence

Participating gates: `verification`, `acceptance_check`, `docs_current`. For fresh managed runs, each requires a clean committed snapshot with commits since allocation, or valid executor-declared no-change evidence, in addition to its ordinary checks.

The producer supplies `workspace_managed=true`, `workspace_snapshot` (`managed=true`, `dirty`, `result_ref`), and the opaque completed `artifact`. The committed reference contains `repository_common_dir`, `branch`, `base_commit`, `head_commit`.

For a private checkout, the snapshot also carries `checkout_common_dir`, the absolute path to the checkout’s Git common directory. Verification checks that directory while the receipt identifies the retained source branch.

Non-managed calls preserve their ordinary verdict and carry the INFO label: **standalone check verdict, not evidence of work**.

Payload version: **1**. Encoded payload: **16384 bytes** maximum. Completed stdout inspection: **65536 bytes** maximum (final suffix).

| Field | Type | Required | Max UTF-8 bytes | Max entries |
|---|---|---|---|---|
| `version` | integer (1) | true | — | — |
| `reason` | nonblank non-placeholder UTF-8 string | true | 4096 | — |
| `checks` | array (at least one check) | true | — | 32 |
| `checks[].name` | distinct trimmed nonblank non-placeholder UTF-8 string | true | 256 | — |
| `checks[].result` | nonblank non-placeholder UTF-8 string | true | 2048 | — |

Block delimiters: `<weft-no-change>` and `</weft-no-change>`. See the provider-neutral block requirement in `sdlc-contract/workflows/prompt-capabilities.md`. Structured producers may supply `artifact: {"no_change": <payload>}` instead.
The v1 objects are closed: required fields cannot be null, duplicate or unknown keys and trailing JSON are refused, strings must be nonblank valid UTF-8 and not placeholder values after trimming and case-folding, and check names are distinct after whitespace trimming with case preserved. Missing evidence refuses an empty managed run; a malformed or contradictory supplied declaration beside a changed tree is a correctable completion-evidence finding under the existing revision budget, and malformed supplied evidence beside an unchanged tree still refuses. A dirty snapshot cannot be waived by a payload.
<!-- /weft:generated id=run-evidence-doc -->

## Submitting a no-change result

For a legitimate investigation that needs no changes, end the **completed final
stdout** answer with the block shown below. Put each delimiter on its own line with no leading or trailing spaces. Emit exactly one block and follow it only with whitespace.

```text
<weft-no-change>
{"version":1,"reason":"The requested behavior is already correct.","checks":[{"name":"Inspect the relevant implementation","result":"The existing behavior satisfies the requested condition."}]}
</weft-no-change>
```

Do not write an evidence file or make an artificial commit to turn an investigation
into modifying work.
Structured producers may instead set the opaque `artifact` to
`{"no_change": <payload>}`. Unknown members in that object refuse. The field names
are case-sensitive; missing, null, blank, duplicate, unknown, oversized or wrongly
typed payload values refuse. Names are unique after surrounding whitespace is
trimmed, with case preserved. If a long answer's retained suffix has
no block, that is missing evidence. A malformed declaration beside an unchanged
tree still refuses; beside a changed tree it is a correctable finding under the
existing revision budget, so completed work is not discarded. Progress messages,
stderr and prior attempts do not supply this declaration.

The declaration is **engine-reported evidence**, not runtime attestation that its
listed checks ran or that arbitrary acceptance prose is satisfied. Verification
still runs its ordinary build/test checks; docs_current still verifies registered
regions after root admission. For valid no-change evidence, acceptance_check makes
its modification-only diff/file-intersection checks inapplicable. For a modifying
managed run it uses only the supplied base..head interval, and Git inspection
failures refuse. It does not guess origin/main for managed evidence.

Non-managed calls preserve their ordinary behavior, including ephemeral/non-Git
checks, and carry the INFO label **standalone check verdict, not evidence of work**.
The label accompanies both passing and rejected evaluated verdicts. Such a verdict
alone is not proof of run production. Managed single-shot and capstone producers
use the same block/object interchange contract. Fresh workflow and flat producers
are covered; startup resume freshness and flat terminal result-reference parity
remain separate work. A gate snapshot is not a durable replay snapshot or a
terminal delivery promise.
