# Workflow prompt capabilities

`software-engineering` uses ordered `prompt_sections` version 1. Each section
selects `text` only when every `requires` entry is satisfied; otherwise it selects
`otherwise`. Concatenation preserves literal bytes. Variable interpolation comes
after selection. The legacy `prompt_template` contains the complete neutral
instruction, so consumers that ignore the new fields receive usable guidance.
Strict older decoders may refuse the definition instead. Missing declarations or
missing observation ports grant no provider or validator features.

| Feature | Authority | Requirement | Supported instruction |
| --- | --- | --- | --- |
| Independent design attestation | Selected review-policy provider's daemon component | `review:design-attestation-v1` declared in the component manifest | Run `weft designs attest`, including the revised-design attestation procedure |
| Commit for retained delivery | Host CLI prompt renderer and managed acquisition | `workspace:named-result-v1` actual run fact | Commit locally on the current branch; do not push |
| Managed no-change evidence | Runner carriage and selected gate validator | `workspace:managed-evidence-v1` actual run fact AND `run-evidence:no-change-v1` declaration of every participating bound gate | Emit the version 1 [no-change block](#managed-no-change-block) when no changes are needed |

The bundled local provider declares attestation on `daemon` and evidence validation
on `gates`. Run facts are established after managed workspace readiness, from the
acquisition identity and retained-result/evidence paths. A manifest cannot grant
these run facts. Providers may enhance core delivery but cannot remove its prompt
instruction by omitting a provider declaration.

The host supplies the commit instruction to managed CLI invocations, including
prompt-only runs. Workflow authors can use `workspace:named-result-v1` to select
other workspace-specific guidance. The stock workflow supplies neutral delivery
guidance for consumers that render the YAML on its own. For older workflow
copies carrying the canonical commit line, the host preserves the existing line.

Gate requirements intersect their named selectors with actual workflow bindings.
At least one binding must participate, and all participating selected validators
must declare the feature. Local overrides, declared review routes, declared gates
routes and review fallback use the same selection as evaluation. Inactive,
superseded and unrelated providers lend no support. Capability declarations are
promises, not proof of callable handlers. Existing gate admission still applies.

| Run and selected declarations | Attestation | Local commit | No-change block |
| --- | --- | --- | --- |
| Managed delivery, both declarations | Present | Present | Present |
| No run facts and no declarations | Neutral | Neutral | Neutral |
| Named delivery, evidence validator, no attestation | Neutral | Present | Present |
| Managed delivery, attestation, no evidence validator | Present | Present | Neutral |
| Named delivery and no provider declarations | Neutral | Present | Neutral |
| Non-managed local execution | Present | Neutral | Neutral |

Observations are captured per invocation, copied, and validated before engine
attempts. Changed selected bindings refuse further execution and require restart;
a retry cannot silently switch provider policy. Literal workflows without sections
retain their existing behavior.

The stdlib-only `workflowprompt` conformance table specifies supported presence,
unsupported absence, frozen complete prompts and mixed authority cases. Consumers
supply an adapter that observes actual delivered instructions. The contract owns
expectations; it supplies no shared runtime selection implementation.

## Managed no-change block

A provider declaring `run-evidence:no-change-v1` must accept a valid version 1
payload between `<weft-no-change>` and `</weft-no-change>` marker lines according
to the stock prompt's requirement:

Use exactly one block at the end of completed stdout. Each opening and closing
marker must be on a line by itself with nothing else on that line, including
no leading or trailing spaces or tabs. Only whitespace may follow the block.

Recognition normalizes CRLF to LF and compares complete lines exactly; a lone CR
is not normalized. Inline mentions and backticked or indented marker text are
ordinary output, not declarations. Providers must refuse unmatched, repeated,
nested or nonterminal blocks. Absence of a declaration is distinct from a malformed
declaration; malformed evidence cannot be waived by an accompanying committed change.
