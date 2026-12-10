# internal/executor — R-WorkerProfile quarantine log

This file tracks recent fixes that landed while R-WorkerProfile
(an internal release) was being designed. R-WorkerProfile
distinguishes two worker shapes:

- **EphemeralSandboxWorker** — remote sandbox jobs that materialize a
  workspace from a tarball, execute, and tear down.
- **PersistentProjectWorker** — self-managed daemons that already run
  in a real git `project_root` on a developer's machine.

While diagnosing a "zero diff" symptom in the local opencode path, several
fixes landed on `main`. Some are correct final-shape fixes that survive the
refactor; one is a stepping stone that exists only to unblock the symptom and
**must be removed in Phase 4**.

## Stepping stones (temporary — removed in Phase 4)

| PR | Commit | What it added | Why it was a stepping stone | Removed by |
|----|--------|---------------|------------------------------|------------|
| weft#77 | `125670d7` | `internal/executor.WorkspaceSetter` interface and `cliExecutor.SetWorkspace`; opencode-specific `--dir` flag and `opencode/` model prefix inside the generic `cliExecutor` | Put mutable workspace state on the executor instance, and embedded opencode-specific arg construction inside a generic CLI executor. This conflated the two worker shapes the release is separating: workspace path is a per-execution input, not executor-instance state, and CLI-specific argv shape belongs in a CLI-specific adapter. | **Phase 4 (an internal task) — DONE.** `WorkspaceSetter` was deleted, `Executor.Execute` now takes `workspace string` as an explicit per-call parameter, and opencode arg construction lives in `internal/cli/opencodeadapter`. The generic CLI primitive moved to `internal/cli/cliexec`. |

## Final-shape fixes (permanent — survive the refactor)

The sandbox upload, proxy credential, and patch evidence rows record historical fixes in a separately maintained worker implementation.

| What it fixes | Why it's final shape |
|---------------|----------------------|
| Local opencode executor honors the daemon-level `--skip-permissions` flag. | `skipPermissions` is a daemon-level user setting; the executor must honor it regardless of worker shape. There is no cleaner place to put this: every executor that fronts a permission-prompting CLI needs the same pass-through. |
| Sandbox-tarball workspace upload uses `worker.GitTrackedFiles` (was previously `nil`, which uploaded an empty / wrong-shaped tarball). | Independently of how workspace gets into the executor, an EphemeralSandboxWorker must materialize the *tracked* set, not whatever happens to be on disk. This is the correct contract for tarball-based workspace transfer and stays after Phase 4. |
| `openCodeEnv` only injects the dummy `OPENCODE_API_KEY=proxy-injected` placeholder when `INFERENCE_PROXY_URL` is set (i.e., the inference-proxy sidecar exists). | Without this guard, a local PersistentProjectWorker running the same code path would clobber the user's real opencode credentials with the proxy placeholder. The guard correctly scopes the dummy key to the remote-sidecar topology, which is exactly the EphemeralSandboxWorker shape. Final. |
| `attachPatchEvidence` fails the task with `NO_WORK_PRODUCED` when `PATCH_EVIDENCE_REQUIRED` is set and the diff is zero. | Enforces R-Patch's contract: a task that promises a patch must produce one. This is a correctness check, not a workaround, and is independent of worker shape. |

## Phase 1 deliverable

- `WorkspaceSetter` carried a `// Deprecated:` block referencing this
  release id and Phase 4's task id.
- This file documented the stepping-stone vs final-shape distinction.
- No logic changes; `go build ./...` clean; existing tests passed.

## Phase 4 deliverable

- `internal/executor.WorkspaceSetter` and `cliExecutor.SetWorkspace` are
  **deleted**. The interface no longer exists; no caller can implement it.
- `internal/executor.Executor.Execute` now takes `workspace string` as
  an explicit per-call parameter. Every implementation (cliexec, opencode
  adapter, MockExecutor, StdioExecutor, codex, claude, opencode subpkg)
  honors this signature.
- The generic CLI primitive is now `internal/cli/cliexec.CLIExecutor` —
  shape-agnostic, with no opencode references.
- Opencode-specific arg construction (`--dir <ws>`, `opencode/` model
  prefix, `--dangerously-skip-permissions`) lives in
  `internal/cli/opencodeadapter`. This is the only place in `internal/cli`
  that knows the word "opencode".
- The three R2 Wave 1 regression tests
  (`TestCliExecutor_OpenCodeWiringRegression`,
  `TestCliExecutor_OpenCodeProviderPrefixedModelUntouched`,
  `TestCliExecutor_OpenCodeSkipPermissionsAddsFlag`) ported into
  `internal/cli/opencodeadapter` as their `TestAdapter_*` successors.
  Two new tests were added: `TestAdapter_WorkspaceFlowsFromExecuteParam`
  (asserts the explicit parameter, locking out re-introduction of the
  setter shim) and `TestAdapter_EmptyWorkspaceOmitsDirFlag` (defines
  empty-workspace behavior for direct adapter callers; managed dispatch
  always supplies its per-lease workspace).
- `go build ./...`, `go vet ./...`, and `go test ./... -count=1` all
  pass.
