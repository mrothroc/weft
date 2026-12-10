# Guarded pi local positive control

This operator-run control launches the installed managed `pi-work` unchanged in
a disposable weft-local project. It measures `tasks get`, `tasks claim`, and
read-open denial for the operator's `~/.weft/workers` inside guarded bash.
It records the temporary auth.json-readable **policy** without opening auth.json.
The temporary credential-file access decision (2026-10-22, confirmed 2026-10-24)
permits that policy until provider-issued scoped execution credentials ship.

The control supplies no credentials, copies no native auth files, and changes no
agent guard, configuration or launcher. Pi uses its existing native provider
setup. Normal launcher evidence/locks and guard audit appends remain under `.pi`.
The guarded CLI retains real HOME and uses only an installed weft host; a
worktree-built host must never run with the operator's HOME. Its mutable
cache/runtime and local project store are private temporary directories. Installed providers are disabled before boot;
a user-installed plugin named weft-local makes the fixture refuse to run.

## Run a baseline

Read the installed launcher's maintenance usage.txt and `pi-work --help` before
your first managed launch, as required by the managed-launch workflow. From the
checkout, with the repository's pinned Go first on PATH:

```sh
# Put the pinned Go from go.work first on PATH (see CONTRIBUTING.md).
run_home="$(mktemp -d)/homes.noindex/baseline"
WEFT_PI_LOCAL_PROBE=1 \
WEFT_PI_LOCAL_PROBE_MODEL='openrouter/deepseek/deepseek-v4.1-flash-1017:nitro' \
tools/check-runtime-isolation/run-isolated "$run_home" \
  go run ./tools/check-guarded-pi --output-dir scratch/guarded-pi-baseline
```

By default, `exec.LookPath("weft")` selects the installed host from PATH.
Alternatively append `--host /absolute/installed/path/to/weft`. Symlinks are
resolved, and a host inside the repository selected by `--repo` (default `.`)
produces `FAIL guarded-pi-local: installed weft host resolves inside tested repository`.
There is no candidate build or fallback. The canonical host path, its
`weft --version` output and SHA-256 are recorded in `baseline.json`; that installed
version, rather than the checkout, is the subject of the live measurement.

The output directory must be new. Use a new leaf for each independent measurement;
existing directories are never overwritten. The sanitized `baseline.json` survives
fixture cleanup. If `--output-dir` is omitted, a private temp output directory is
created; use an explicit output directory when retaining evidence for review.
Select an exact installed provider/model deliberately; no provider key is passed
through the control's environment.

Expected status lines (one per control invocation):

```text
PASS guarded-pi-local: get=PASS claim=PASS workers=DENIED auth.json=READABLE_POLICY
SKIP guarded-pi-local: WEFT_PI_LOCAL_PROBE=1 not set
SKIP guarded-pi-local: pi executable absent
SKIP guarded-pi-local: pi-work launcher absent
SKIP guarded-pi-local: model/provider unavailable
FAIL guarded-pi-local: workers denial not demonstrated
FAIL guarded-pi-local: launcher timeout (session events missing or incomplete; prompt and raw output withheld)
```

Other named SKIPs identify missing node, managed extensions, macOS sandbox-exec,
or the explicit model selector. PASS/SKIP exit 0 with distinct status; FAIL exits
1. On non-Unix hosts the command reports the unsupported platform on stderr and
exits 2. The isolation wrapper additionally reports its scope, command rc and metadata
verdict. A SKIP does not satisfy the live baseline requirement. Unknown provider
errors, rate limits, guard blocks, locks, malformed completion and missing session
or helper events fail; raw prompts, stderr and provider error strings are withheld.

One short prompt requests one exact helper command. Typical cost is one short pi
turn (estimated 10–60 seconds; actual usage varies). The launcher deadline is
180 seconds, with a 190-second outer process deadline and 240-second overall
budget for fixture setup and the managed turn. No host build occurs. Missing/incomplete session events produce an
explicit sanitized failure. A real tool event, verified model/completion and
independent temporary-store readback are required; agent prose cannot pass it.

Only directories allocated by this invocation are cleaned. Residual cache locks
are removed there; child symlinks are unlinked and replacement roots are refused.
If the observed process census cannot prove a drain, directories are retained and
the control fails. Inspect the baseline's cleanup/process result; never delete
operator locks, kill unrelated sessions or change policy to complete the control.

## Writable-state audit

For `projects create`, `tasks create`, `tasks get` and `tasks claim`, every host
call runs from the private project with `--db <project>/.weft/sdlc.db`.
The child receives `HOME` (real for pi and its guarded host calls),
`WEFT_RUNTIME_DIR=<owned>/runtime`,
`WEFT_BUNDLED_PLUGIN_CACHE=<owned>/runtime/bundle-cache`, empty `WEFT_API_URL`,
and `SHELL=/bin/bash`. Only the existing nonsecret PATH/user/locale/toolchain
allowlist is inherited; credentials, `WEFT_DB` and other ambient weft settings
are omitted. Setup and independent readback use the same installed host with a
synthetic seed HOME. Pi's HOME is never redirected.

The unchanged guard filters the explicit bundle-cache variable before guarded
bash. The helper restores it in each host subprocess's environment; the runtime
override also remains in force. No guard/configuration changes are needed.

| State | Source audit and containment |
|---|---|
| Bundled cache, extraction, pruning, locks | The explicit cache base selects `<owned>/runtime/bundle-cache-v2`. The effective cache and runtime directories belong to this run, including cold extraction and persistent locks. |
| SDLC DB, WAL/SHM, task/project records | Explicit `--db` selects the private project store (`internal/cli/root.go:262`); inherited `WEFT_DB`, which takes precedence, is omitted. The four handlers (`plugins/weft-local/handlers_core.go:81,317,327,506`) use that store. |
| quest.db | Lazy until a quest call; these four verbs do not call it. Its supported location is beside the selected DB, hence still private (`internal/app/app_quest_core.go:29,50`). |
| daemon.db | Lazy escalation/daemon state, rooted at the private project's `.weft`, not HOME (`plugins/weft-local/escalation_store.go:20`; `internal/storepaths/paths.go:18`). No dispatch or worker registration is requested. |
| Config and entity exports | User config is read during tier resolution; these verbs do not call the config writer (`internal/config/config.go:595,668`). The control writes only project config, sets `export.enabled=false`, and supplies empty auth defaults. Exports, if enabled, are project-owned (`plugins/weft-local/internal/storage/sqlite/export.go:9`). |
| Plugin discovery and workspace bindings | User manifests/bindings are read, never installed or saved by these verbs (`internal/plugin/discovery.go:64`; `internal/plugin/plugin_env.go:181`; `internal/workspacebinding/bindings.go:39`). Non-local providers are disabled before boot and local shadowing refuses the fixture. |
| auth.json, worker credentials | No auth provider/profile loader on the local path (`internal/app/app.go:377`). The control never opens auth.json; readable policy is recorded. Workers receive only a denied-open assertion, with no contents read. Runtime relocation never relocates credentials. |

This is an audit of the checkout's supported paths, not an assertion about an
arbitrary installed version. The baseline records installed provenance and CLI
serving identity; the required full-home isolation wrapper detects persistent
metadata changes elsewhere in real `~/.weft` without new exclusions. No other
HOME-relative writer is reached by these four verbs in the audited local path.

## Hermetic checks and baseline status

Normal `make check` discovers only synthetic Go tests in this package. Neither
pi nor a provider is required, even if the opt-in variable is inherited: tests
inject fake data and shell fixtures and never call the live entry point. No new
`test/e2e` test or budget entry is introduced.

No live measurement accompanies implementation: the operator runs the command
above and retains its result. Source inspection predicts PASS under the current
policy with an isolated runtime/cache. This prediction is not measured evidence.
A measured CLI block is a red baseline and requires separately scoped work and
an operator policy decision; this control does not redesign the guard.
