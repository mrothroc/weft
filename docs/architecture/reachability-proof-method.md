# Proving a symbol is unreachable — which instrument answers which question

This repository deletes dead code regularly. Two instruments get used for it, they answer
**different questions**, and conflating them has already almost deleted a live symbol.

## The two questions

| question | instrument | standing |
|---|---|---|
| Is this symbol reachable from anywhere in the module? | whole-module symbol search | **load-bearing** |
| Does the test suite reach this symbol? | panic probe | corroboration only |

## ⛔ A panic probe does not measure reachability

Replacing a symbol's body with `panic("PROBE")` and watching the suite stay green proves only that
**no test** exercises it. A symbol with a real production caller whose caller has no test returns
green.

Measured 2026-09-05 on unmodified `main`:

```
panic("MUTATION PROBE") in IsTransientGateError        internal/mcp/gate_error.go
go test ./plugins/weft-local/embeddedstorage/... -count=1
  ->  ok  …/embeddedstorage  4.556s      GREEN
```

while the symbol is called in production, cross-package:

```
plugins/weft-local/embeddedstorage/storage_handler_release_transitions.go:66
    if mcp.IsTransientGateError(err) {
```

An agent following "green means dead" would have deleted working code. The grep is what caught it.

### When a probe is admissible as more than corroboration

Only alongside a **known-live control that routes through production**, not through a test body.
The strongest instance recorded here: panicking `ResourceRouterAdapter.HasProvider` failed a test
via production `initServices` — the same function that would have wired the symbol under test. That
demonstrates the suite *can* observe that class of wiring, which is what makes its silence about a
sibling mean something.

### ⭐ The job a probe does do well

Before deleting, it answers **"would anything have noticed?"** If the suite stays green with a panic
in place, nothing was covering the symbol — so a green suite *after* the deletion is equally
uninformative. Used that way the probe is a discriminator on the **suite**, which is exactly what a
deletion needs and what a bare post-deletion green cannot supply.

⚠️ Note the exact wording: green means **"no test reported reaching it"**, not "no test executed
it". A caller that `recover()`s the panic executes the probe and still passes. Production panic
recovery is normal in HTTP middleware chains, so this is not hypothetical: any service with a
recovering router middleware behaves this way.

### ⭐⭐ The mirror case: a probe can go RED on code with NO production caller

The false green above deletes live code. The **false red** is the other half, and it *blocks a
correct deletion* — the same instrument failing in the opposite direction. Measured 2026-09-05 in
another codebase on an HTTP validation middleware constructor, at the revision before it was
retired:

```
panic("CAPSTONE PROBE: NewValidationMiddleware")   (mutation confirmed to COMPILE, exit 0)
go test ./…/internal/adapters/http/ -count=1
  --- FAIL: TestValidationMiddleware_ValidRequest
  panic: CAPSTONE PROBE: NewValidationMiddleware [recovered, repanicked]        RED
```

…while every reference to the symbol at that revision lives in its own file or its own `_test.go`,
and the production chain built in `router.go` — `PanicRecovery → RequestContext → Tenant → Logger →
Cache → mux` — never contained it. **The subsystem was thoroughly tested and never wired.** The red
came entirely from test-side construction.

So the probe answers a **coverage** question in both directions and answers reachability in neither:

| observation | what it actually establishes |
|---|---|
| the run passes | the mutation caused no *reported* failure in this run — not that nothing executed the symbol (see `recover()` above) |
| a failure attributable to the injected panic | something executed the probe in this run. **Read the stack** — the path may be entirely test-side |

Read as reachability, **a pass deletes live code and a failure preserves dead code.** What separates
the two is the whole-module reference sweep *plus* the production wiring at the entry point.

### ⚠️ A test NAME is not a scope

Two independent measurements, from opposite directions, on the same symbol:
`TestValidationMiddleware_CleanupStaleRateLimiters` — the test named for `Cleanup` — never calls
`Cleanup`. It calls `getRateLimiter` and asserts non-nil. Panicking `Cleanup` left the package at
183 RUN / 183 PASS, and `Cleanup` had zero callers of any kind at the revision where it was deleted.

Never infer that a symbol is covered because a test is named after it. Read the body.

## Method traps that make a probe silently useless

- ⛔ **Go aborts the test binary on the first panic.** Two symbols probed in one run report only the
  first; the second reads as "nothing else was reached". **One symbol per run.**
- ⛔ **Verify the mutation landed and compiles** (`go build` exit 0) before trusting either arm. A
  probe that fails to compile produces a red that looks like a caught reference.
- ⛔ **Restore from a verified copy, never `git checkout --`** — that discards sibling work in the
  same tree.

## Search traps that make the grep half useless

- ⛔ **`grep -rn` prints paths without a leading `./`**, so a filter like `grep -v '^\./internal/foo/'`
  excludes nothing and counts a package's own files as external. This produced a confident wrong
  answer four separate times in one session. Prefer `git grep <sym> <tree-ish> -- '*.go' ':!vendor'`,
  which also immunises against a stale working checkout.
- ⛔ **Restrict to `-- '*.go'`** when claiming a symbol is gone from *code*. A tree-wide grep counts
  markdown and shell comments and will report a completed deletion as incomplete.
- ⛔ **A hit may be another package's own definition** of the same identifier — including vendored
  code. Confirm each hit is a *call into* your package.
- ⛔ **Always run a positive control in the same invocation.** A zero is only evidence if the same
  command, same flags, same run returns non-zero for a symbol you know is reachable.

## ⚠️ `go build ./...` does not cover this repository

`go.work` declares three modules:

```
use ( .  ./core  ./sdlc-contract )
```

`go build ./...` from the repo root compiles **only the root module**. `core/` and `sdlc-contract/`
must be built explicitly, or a deletion that breaks them passes local verification and fails later.

## Related

- `docs/architecture/host-binary-staleness.md` — attribute a result to the binary, not the checkout.
