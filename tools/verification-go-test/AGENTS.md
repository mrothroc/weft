# tools/verification-go-test — agent orientation

The launcher the weft-local verification gate uses for Weft's own Go tests. It
selects the pinned toolchain, builds the binaries the tests execute, and keeps the
Go test build context. Full contract:
[verification-pipeline.md](../../docs/architecture/verification-pipeline.md), including
§ Binary consumers.

- **Three build tags, three test sets.** Untagged tests cover the launcher.
  `weft_repo_lint` adds the repository lint step; the generated gate command builds
  with it. `weft_lint_dispatch` is an opt-in
  replay through real ad hoc dispatch. No check runs it for you.
- **The dispatch replay needs the verified linter in `XDG_CACHE_HOME`.** Under a
  fresh isolation HOME it fails with `verified linter unavailable (exit status 3)`,
  on `main` too. Export the cache that holds the installed linter first; see
  [verification-pipeline.md § Binary consumers](../../docs/architecture/verification-pipeline.md#binary-consumers).
- **Edit Weft's consumer declarations in `tools/gen-weft-process`**, never in the
  generated `.weft/process.yaml`, then run `make generate-weft-process`.
