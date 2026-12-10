# internal/scripts — the shell guards `make check` runs

Shell implementations behind Makefile guard targets. Which of these guards is proven, and
at which tier: **[docs/architecture/guard-proof-inventory.md](../../docs/architecture/guard-proof-inventory.md)**.
How to prove one: **[docs/architecture/mutation-proof-method.md](../../docs/architecture/mutation-proof-method.md)**.

- **Exit-code contract: 1 = a genuine finding; 2 = could not evaluate** (argument misuse,
  a `git`/`diff`/`cmp` failure, a required tool such as `jq` not on PATH). Never report one
  as the other — a finding sends the reader to a remedy that cannot fix an unreadable input.
  `verify-bundled-compare` resolves `jq` before reading the inventory for that reason; a
  malformed committed inventory stays a finding (exit 1).
- **A shared comparison seam alone does not prove target wiring.**
  `verify-generated-selftest` now also runs the real Make target, registry and producer
  registrations in a disposable full repository, checking refusal, byte preservation
  and restored green. `verify-bundled-package-selftest` still proves its comparison
  seam only. The historical overclaim and current limits are in the proof inventory.
- **The two scripts deliberately differ in `set` posture.** `verify-generated-drift`
  captures and forwards the helper's exact status with `set -u`; findings and inability
  to evaluate remain distinct. `verify-bundled-compare` uses `set -e` as a backstop over
  `|| true`-guarded `jq` calls. Read the status handling before changing either script.
- **An extraction can silently introduce a fail-open.** Moving a recipe that ran under
  `set -e` into a script with only `set -u` once made a failed test expression read as false
  and print `OK` on an empty inventory. After extracting, prove every refusal branch again.
- **A selftest that proves a refusal must print the refusal**, so its green output contains
  `ERROR:` lines (`verify-golangci-lint-version-selftest` prints them, as do its
  install-pin and hook refusals). Read exit statuses
  from their own files; never grep a log for `ERROR` to decide pass or fail.
- **Pin validation and the verified install are shared, not copied.**
  `internal/scripts/golangci-lint-bin` is the one place the golangci-lint pin is
  validated, its recorded module checksum (`golangci-lint.sum`) is read, and the
  checksum-keyed install directory is computed. It refuses an empty/malformed
  pin, or one with no recorded checksum, BEFORE any path exists. `install`
  refuses a module whose sum differs from the record; `resolve` prints only the
  install whose receipt matches (exit 1 otherwise, exit 3 when absent) and never
  falls back to PATH. The receipt also records the build Go, which must be at
  least the repository toolchain. A fixture that fakes the linter must record a
  checksum for its pin, give its repository a Go directive, and write the receipt
  with `go_version`, as the hook selftests do.
- **Config verification uses the pinned linter's embedded schema, offline.**
  `internal/scripts/golangci-config-verify` is the shared path for make lint and
  pre-commit. `verify-golangci-lint-config-selftest` uses the real pinned binary
  with closed proxy endpoints: the real config must pass and an unknown key
  must fail before analyzers run. The Make and hook fixtures prove both consumers
  refuse. Missing binaries produce an explicit skip; other lookup failures refuse.
- Restore a mutated script from saved bytes, never with `git checkout` — worktrees share one
  git common dir.
