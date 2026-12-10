---
name: doc-currency
description: >-
  Use when updating Markdown docs to reflect current code — sorts claims
  into generated / deleted / prose, then runs the doc-currency gate.
---

# Keep source-derived Markdown current

Use generated regions only for documentation facts that source code or data can
derive mechanically. Treat every factual claim you add or touch as one of
three kinds:

- **Derivable:** counts, thresholds, configuration values, command lists, and
  rule tables. Put these in a generated region backed by a registered
  generator. Never copy the current value into prose.
- **Decorative:** facts such as a test count or issue count that do not change a
  reader's decision. Delete them; they add maintenance cost without guidance.
- **Reasoning:** why a choice was made, what evidence calibrated a threshold,
  or what failed previously. Keep this in prose because it is durable context.

The facts most likely to drift are exactly the facts cheap to generate, while
content that cannot be verified usually does not need a hand-maintained value.

## Discover coverage and drift

Start with:

```bash
weft doc-regions verify --output json
weft doc-regions list --output json
```

A failing region is provably stale relative to its generator. Age is only a
weak follow-up heuristic: use last-commit time for clean tracked files, and
mtime only for modified or untracked files. Never take the maximum of commit
time and mtime; a fresh clone makes every mtime recent. Group old files by
commit identity, not date, to spot batch-written documentation that may merit
review. An old file whose generated regions verify is stable, not stale.

## Add a generated region

The Markdown contains an id, never a command:

```text
<!-- weft:generated id=behavioural-rules -->
generated body
<!-- /weft:generated id=behavioural-rules -->
```

Register that id and its required target in `.weft/doc-generators.yaml`, then
commit the registry so fresh clones and CI use the same declarations:

```yaml
version: 1
generators:
  behavioural-rules:
    command: ["go", "run", "./tools/gen-rules"]
    description: "Rules derived from the authoritative classifier"
    target: docs/OBSERVABILITY.md
    timeout: 30s
```

Commands are argv arrays and are executed directly from the repository root;
there is no shell interpolation. Generator stdout is the exact replacement
body. It must be non-empty valid UTF-8, use the target's newline convention,
end with that newline, and contain no generated-marker token.

## Edit and verify

For every factual claim touched:

1. If it is derivable, add or reuse a region and generator. If generator work
   is out of scope, delete the copied value and point to its source instead.
2. If it is decorative, delete it.
3. If it is reasoning, keep or improve the prose.
4. Run `weft doc-regions sync`, inspect the diff, then run
   `weft doc-regions verify`.
5. Report both what changed and which decorative facts were deleted.

Use `weft doc-regions verify --paranoid` in CI. It runs each generator twice
and rejects byte differences; the transition gate intentionally runs the
single-pass form. Byte-stability across two
consecutive runs in one environment is not determinism across environments.

## Author generators defensively

- Name and read the exact authoritative source files. Missing source must make
  the generator fail; never substitute a hardcoded default.
- Sort every collection and escape Markdown metacharacters in interpolated
  values.
- Assert a semantic invariant, such as a minimum row count, and fail loudly
  when it is violated.
- Emit no timestamps, hostnames, PIDs, absolute paths, locale-dependent text,
  or randomness.
- Perform no writes and no network access. `verify` never writes Markdown, but
  it cannot prevent a generator from having side effects.
- Require no credentials. Generators run in a small sanitized environment
  that retains only `PATH` and standard home/toolchain-cache path variables.
- Register the target beside the argv command and timeout.

Generators are build tooling and have the same trust as repository tests and
build scripts. A pull request can change both registry and generator; this is
not a security boundary for privileged CI. Projects that run untrusted changes
with privileges must evaluate a trusted base revision or use their existing CI
sandbox.

## Enforce a lifecycle transition

Declare the compiled `docs_current` gate and bind it explicitly; bundle gate
inventory alone does not activate anything:

```yaml
gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: docs_current
    auto: true

gates:
  docs_current: {}
```

The plugin CLI route is `weft doc-regions sync|verify|list`. This uses today's
two-level plugin proxy; it does not add a nested core-owned `docs regions`
command.

Consult `weft gate run --help` for the catalog-owned evidence and workspace
admission contract. When configuring a worker, account for the trust implied
by admitting a documentation workspace: its registry selects commands to run.
Do not widen the root allowlist just to silence a refusal without considering
those generators.

Worker-created ephemeral roots can use the separate host attestation channel.
The plugin admits only the exact provisioned directory while its acquisition is
live. Settlement, lease loss, abort, expiry or worker death removes that authority,
even when the directory remains. Evidence cannot declare a root attested, and a
failed attestation never falls back to a broader root. Non-managed results retain
the standalone-check label. Direct diagnostic calls keep the existing allowlist;
configure a dedicated review root only as a deliberate generator-execution grant.

## Limitation

The gate covers only declared regions and proves only byte equality with the
registered generator's output. A Markdown file with no region is uncovered,
and a wrong generator can faithfully reproduce a wrong claim. Do not say that
documentation cannot drift.
