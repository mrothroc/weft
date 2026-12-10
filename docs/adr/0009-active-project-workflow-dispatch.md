# ADR 0009 — Dispatch the active project workflow through the shared file loader

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator-ratified 2026-09-20; implements the binding operator decision below
- **Date:** 2026-09-19
- **Decider:** implementing agent `codex-af-303`
- **Related:** [ADR 0004](0004-gate-configuration-contract.md); an internal task (AF); operator KB decision
  `62bdca18-ab12-4086-a8e6-d984a79e6f26`

The stored-task absence and force behavior in this record was amended by
[ADR 0020 §6](0020-run-identity-and-dispatch-placement.md#6-keep-a-documented-no-workflow-branch-inside-the-seam).

## Context

The published custom-workflows contract selects `.weft/process.yaml`, then
`.weft/workflows/default.yaml`, then plugin-provided patterns, then the core
embedded fallback. `runWorkflowShow` validated and printed the file tiers, but
`ProcessResolver.Resolve` only searched its startup cache of plugin patterns
and the embedded fallback. A validated project file could neither be named in
`--workflow` nor selected automatically during task dispatch. Worker policy
end-to-end tests bypassed this gap by injecting YAML into queued task specs.

The operator resolved the authority question in KB
`62bdca18-ab12-4086-a8e6-d984a79e6f26`: this is a defect against the published
contract. The active file is authoritative, and its original bytes must reach
the dispatched lease. ADR 0004 continues to govern gate-field acceptance at
each tier; this repair adds no gate implementation surface.

## Decision

Put `LoadProjectWorkflowFile` and its `ProjectWorkflowFile` result in the
separate, domain-neutral `core/process` module. The helper owns the single
file-tier walk, structural validation, and tier-1 gate-body rejection. It
returns the source path, tier, parsed definition, and untouched YAML bytes,
or nil when neither file exists. Unreadable or invalid files fail closed.
`LoadWithOptions` delegates its first two tiers to this helper.

`runWorkflowShow` uses the same helper, retains static inventory validation,
and prints the original bytes. Its bundled fallback and error presentation
remain unchanged. `ProcessResolver.Resolve` invokes the helper at call time,
so file creation, edits, and removal are visible to a long-lived MCP process.
The resolver validates configured gate/precondition registries and builds a
state machine for the selected definition.

With a file present, the only selectable process is that file's `process.name`.
An empty requested name selects it; a matching name selects it. Every other
name, including `default` or a cached plugin pattern, is a collision error
naming the requested process, active file path, and active process, with the
remedy to omit `--workflow` or pass the active name. `AvailableProcesses`
exposes only that name; an invalid file exposes no selectable names, while
resolution reports the error. With no file, existing cache behavior remains.

For an omitted workflow, `resolveTaskEnqueueWorkflow` first consults
`ProcessResolver.ActiveProjectWorkflow`, then the existing project
`process_name` lookup, then returns the no-workflow hint. File-load errors
propagate instead of silently removing gates. `--force` preserves its existing
bypass of automatic selection and returns a distinct hint explaining that
`--force` skipped selection, rather than asking for a workflow source that may
already exist. Explicit workflow handling remains in
`resolveWorkflowSpec`, including `ProcessYAML: string(resolved.RawYAML)` so the
lease carries file bytes without reserialization.

`buildRedispatchWorkflowSpec` is the second caller of the shared
`selectTaskWorkflow` selection used by `resolveTaskEnqueueWorkflow`, retaining
the escalation workflow-state override when resuming.

Rejected alternatives from the operator decision:

- **Only plugin PatternProvider names are dispatchable.** This retracts the
  published project-file contract.
- **Merge file and plugin namespaces, with the file shadowing matching names.**
  This invents a shadowing policy and permits selecting a different workflow
  while the file remains active.

## Consequences

Authoring, runtime loading, and dispatch share one file-selection and
validation mechanism. File-tier workflows can reach workers through normal
MCP enqueue and CLI dispatch, replacing both policy suites' SQL injection.
Comments and formatting survive the enqueue boundary exactly.

Resolution now reads and validates project files per call. The provider cache
remains immutable and the constructor signature is unchanged. Static inventory
validation still belongs to the authoring CLI; configured resolver registries
remain its existing implementation-binding check. This decision does not
change worker gate routing or make declarations into callable implementations.

The shared loader and result belong to core workflow loading; dispatch policy
stays in the host resolver and MCP enqueue surface. The worker, scheduler, and
plugin lifecycle lookup already use the core tier walk and need no edits.

Resolvable names depend on the current project files and provider. They cannot
be derived at generation time, so the dispatch documentation is prose outside
the existing generated region, with no new generated region or Makefile entry.
