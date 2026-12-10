# Documentation Currency

`weft doc-regions` keeps explicitly marked Markdown regions byte-equal to
repository-declared generator output. It does not inspect arbitrary prose and
does not claim that a generator is correct.

## Registry and markers

Create and commit the repository-level `.weft/doc-generators.yaml` declaration:

```yaml
version: 1
generators:
  behavioural-rules:
    command: ["go", "run", "./tools/gen-rules"]
    description: "Rules derived from the authoritative classifier"
    target: docs/OBSERVABILITY.md
    timeout: 30s
```

Then mark the target body:

```text
<!-- weft:generated id=behavioural-rules -->
generated body
<!-- /weft:generated id=behavioural-rules -->
```

Markers inside CommonMark fenced or indented code blocks are examples, not
live regions. Malformed, nested, unmatched, mismatched, or repository-duplicate
markers fail closed. Each registry target is required; deleting its marker is
a policy failure rather than silent loss of coverage.

## Commands

```bash
weft doc-regions list --output json
weft doc-regions sync --output json
weft doc-regions verify --output json
weft doc-regions verify --paranoid --output json
```

Add `--include-untracked` to include untracked, non-ignored Markdown. Discovery
otherwise covers Git-tracked `.md` files and always processes paths and ids in
sorted order. `list` reports every document's region count plus each region's
registry and target status; it never executes generators.

Exit codes are:

- `0`: all applicable checks are current.
- `1`: drift or a policy finding, including stale/orphan/dead/duplicate regions.
- `2`: an operational failure, including bad config or UTF-8, generator crash,
  timeout, oversized capture, marker injection, concurrent edit, or write error.

`verify --output jsonl` emits one strict JSON object per finding for a script
gate and keeps the limitation notice on stderr. JSONL is intentionally limited
to `verify`.

## Execution and writes

Generators run directly as argv, with closed stdin, a per-entry timeout, the
repository root as working directory, a bounded stdout/stderr capture, a small
sanitized environment, and whole-process-group termination through
`core/execproc`. The environment retains `PATH` plus the standard home and
toolchain-cache path variables (`HOME`, `GOCACHE`, `GOPATH`, `GOMODCACHE`, and
`XDG_CACHE_HOME`) so build-tool generators such as `go run` work, while other
ambient variables are removed. Stdout is the exact region body. Empty output,
invalid UTF-8, marker tokens, truncation, or a newline convention mismatch is
an operational failure.

`sync` acquires an exclusive repository lock; `verify` and `list` take shared
locks. Sync evaluates and validates every generator before any write, prepares
same-directory temporary files, hashes targets again to reject concurrent
edits, then atomically renames the prepared files. A byte-identical second sync
does not touch target files.

Generators must be deterministic, credential-free, read-only, and offline.
`verify` itself never writes Markdown, but cannot prevent generator side
effects. Registry commands are project build tooling, not a trust boundary for
untrusted changes in privileged CI.

## Transition gate

Bind the compiled `docs_current` gate to check the documentation alongside the
work being evaluated. Its current evidence and root-admission contract is
published in `weft gate run --help` from the gate catalog; use that contract
when choosing a worker workspace or invoking the gate directly:

```yaml
gate_bindings:
  - transition: {from: in_progress, to: verified}
    gate: docs_current
    auto: true

gates:
  docs_current: {}
```

The binding is mandatory. `bundle.gates` is inventory-only and does not attach
a gate to any transition. Run `verify --paranoid` in CI rather than on every
transition: it runs every registered generator twice and rejects byte
differences, while the transition gate deliberately keeps the single-pass form.

Root admission is intentional: selecting a repository also selects its
generator commands. Treat any expansion of the review-root allowlist as
permission to execute those generators, not merely permission to read files.
See the implementation's `DaemonCapabilities.ResolveGateRoot` and the source
repository's `docs/architecture/code-review-root-allowlist.md` rationale before
widening that scope.

Byte-stability across two consecutive runs in ONE environment is not
determinism across environments: locale, path length, CPU count, map-size
iteration thresholds, and the Go version can all change a generator's output. A
green paranoid run is therefore not a determinism proof.

Worker-created ephemeral roots can use the separate host attestation channel.
The plugin admits only the exact provisioned directory while its acquisition is
live. Settlement, lease loss, abort, expiry or worker death removes that authority,
even when the directory remains. Evidence cannot declare a root attested, and a
failed attestation never falls back to a broader root. Non-managed results retain
the standalone-check label. Direct diagnostic calls keep the existing allowlist;
configure a dedicated review root only as a deliberate generator-execution grant.

## Limitation

A green result proves only that declared regions equal their registered
generators' current output. It does not prove that a generator reads the right
source, that unmarked prose is true, or that documentation cannot drift.
