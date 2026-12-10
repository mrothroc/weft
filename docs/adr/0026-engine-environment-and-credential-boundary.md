# ADR 0026 — Engine environment and credential boundary

- **Status:** Proposed
- **Date:** 2026-12-07
- **Source snapshot:** `220333fced6933afb7a9c666a2d2d2f8b63913b2`
- **Related:** [ADR 0001, Amendment 4](0001-design-primer-authorship-continuity.md#amendment-4--the-executor-claims-a-coordinator-pre-claim-does-not-fail-the-check-it-removes-its-subject), [ADR 0018](0018-workspace-binding-neutral-environment.md), [ADR 0019](0019-execution-model-and-placement.md), [ADR 0023](0023-engine-artifact-write-authority.md), [ADR 0024](0024-stage-artifacts-unix-only.md), [ADR 0025](0025-self-hosted-worker-fleet.md).

## Context

ADR 0019 puts the credential boundary in the stage execution release and calls for
the same guarded workflow across placements. ADR 0023 gives the runner authority
to collect and publish declared artifacts. Authorship still follows the executing
head under ADR 0001 Amendment 4. A task claim by the coordinator before a design
exists can leave the authorship check with nothing to evaluate.

- **CLI launch.** `internal/executor/cliexec/cliexec.go:Run` passes
  `os.Environ()` to `internal/executor/cliexec/launch_git_deadline.go:verifyLaunchGit`.
  `internal/executor/cliexec/launch_git.go:launchGitVerification.prepare` calls
  `internal/executor/cliexec/launch_env.go:filteredLaunchEnv`. That function
  removes `pushCredentialVariables`, `repositorySelectorVariables` and
  inherited `GIT_CONFIG_KEY_*` / `GIT_CONFIG_VALUE_*` through
  `removedLaunchName`. This removes the listed forge and Git credentials,
  SSH-agent and askpass settings, Git selectors and command-config injection,
  and an inherited `WEFT_TASK_TOKEN`. It copies other names, including `HOME`
  and `WEFT_API_TOKEN`, `WEFT_AUTH_TOKEN`, `WEFT_REFRESH_TOKEN`,
  `WEFT_API_KEY` and `WEFT_TENANT_ID` from
  `core/plugin/execution_credential.go:CredentialEnvKeys`. It adds a bound
  task token when present and sets fixed Git prompt settings.
  `launchGitVerification.prepare` sets `PWD` and prepares weft-owned command
  config for the Git probes and engine. `Run` sets `execproc.Spec.ReplaceEnv`
  and supplies the resulting `Env`. `core/execproc/execproc.go:Run` assigns
  an explicit, non-nil `cmd.Env` in this mode, even for an empty input.
- **Git and other launch paths.** `internal/executor/cliexec/launch_git.go:gitPushConfigEnv`
  supplies cooperative Git settings that disable credential helpers, prompts
  and effective push URLs for the checked remotes. KB `1f11efe5` accepts those
  safeguards for OSS and records the residual ability of a determined engine
  to push. The Git probes currently start from the same filtered environment as
  the engine, including a bound token if present
  (`internal/executor/cliexec/launch_git.go:launchGitVerification.prepare`).
  `internal/executor/cliexec/launch_git_path.go:resolveLaunchGit` requires a
  nonempty verified parent `PATH`.
  `internal/executor/codex/version.go:probeCodexVersion` already requests an
  empty replacement environment for its version check. The generic
  JSON-over-stdio executor is a separate process entry point.
  `internal/executor/stdio/executor.go:StdioExecutor.Execute` inventories the
  environment for redaction and leaves `cmd.Env` unset.
  `internal/executor/builtins/builtins.go:Register` registers only Claude,
  Codex, OpenCode and Pi on the stock host. The token is absent from stdio's
  serialized quest due to
  `internal/executor/quest.go:Quest.Credentials`.
- **Plugin precedent.** `internal/plugin/plugin_env_allowlist.go:PluginEnvAllowlist`
  includes runtime and plugin-specific settings.
  `internal/plugin/transport_stdio.go:StdioTransport.baseEnvLocked` enforces
  that list by default and supports observe mode.
  ADR 0018 puts `WEFT_WORKSPACE` in the explicit plugin context. A plugin's
  attached context and declared credentials are its own contract.
- **Task credential.** `core/executor/runtime.go:TaskLease.TaskToken` is
  optional and excluded from general JSON serialization. It is separate from
  `TaskLease.LeaseToken` and `TaskLease.LeaseGeneration`.
  `core/plugin/daemonproto/worker_lease.go:WorkerLeaseResult.TaskToken` is the
  optional wire field and `WorkerLeaseResult.ToTaskLease` reads it.
  `WorkerLeaseResultFromTaskLease` omits it.
  `internal/daemon/runcomposition/engine.go:EngineFactoryFromRegistry` copies
  `TaskToken` from the lease into the in-memory quest.
  `internal/executor/cliexec/cliexec.go:CLIExecutor.buildSpec` and the direct
  CLI adapters pass it to the launcher.
  `internal/cli/auth_exec.go:newAuthExecCommand` separately requests a
  provider credential for an explicit scope, subject and lifetime, validates
  the response, and starts the operator's command with it.
  `executionCredentialChildEnv` strips inherited weft credential names and
  adds the issued `WEFT_TASK_TOKEN` while copying other ambient variables.
  `core/plugin/execution_credential.go:ValidateTaskToken` checks transport
  format. Permission checks belong at the provider.

### Engine login and configuration inputs

The adapter references identify the launch path at the source snapshot.
Login files and provider variables are native engine inputs. They depend on the
installed engine, its configured provider and the login method.

| Engine and weft adapter | Native inputs to account for |
| --- | --- |
| Codex. `internal/executor/codex/executor.go:CodexExecutor.Execute` and `internal/executor/codex/session.go:sessionExecutor.Execute`. | `CODEX_HOME` or `~/.codex` for `config.toml`, file-backed `auth.json` and session state. Login can use the OS keyring. Non-interactive execution supports `CODEX_API_KEY`. A configured provider can read an explicit `env_key`, such as `OPENAI_API_KEY`. The documented OpenAI API-key login also accepts the key over stdin at login time. [Codex authentication](https://learn.chatgpt.com/docs/auth), [Codex configuration](https://learn.chatgpt.com/docs/config-file/config-reference), [Codex maintainer on exec authentication](https://github.com/openai/codex/issues/15151). |
| Claude. `internal/executor/claude/executor.go:ClaudeCodeExecutor.Execute` and `internal/executor/claude/factory.go:NewWorkerAdapterFactory`. | `CLAUDE_CONFIG_DIR` or `~/.claude` for settings, sessions, and file-backed `.credentials.json`, plus user state such as `~/.claude.json`. Login may use macOS Keychain. Direct auth can use `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` or `CLAUDE_CODE_OAUTH_TOKEN`. [Claude Code authentication](https://code.claude.com/docs/en/authentication), [Claude Code settings](https://code.claude.com/docs/en/settings). |
| Pi. `internal/executor/pi/executor.go:Executor.Execute`, `internal/executor/pi/workeradapter.go:WorkerAdapter.Execute` and `internal/executor/pi/session.go:sessionExecutor.Execute`. | `PI_CODING_AGENT_DIR` or `~/.pi/agent` for `auth.json`, `settings.json`, `models.json` and sessions. A chosen provider may use a variable such as `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` or `GEMINI_API_KEY`. [Pi configuration](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/configuration.md), [Pi providers](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/providers.md). |
| Pig. `internal/daemon/executor_catalog.go:Config.executorCatalog` selects the configured `pi` adapter and binary. [weft-local executor example](../../plugins/weft-local/docs/multi-executor.md). | KB `6cd2cb58` records `~/.pig/agent/auth.json` as an example of the worker user's own login. The Pig binary or wrapper owns that location and any extra variable names. Weft has no separate Pig adapter or Pig-specific variable contract (`internal/executor/builtins/builtins.go:Register`). |
| OpenCode. `internal/executor/opencode/executor.go:Executor.Execute` and `internal/executor/opencode/workeradapter.go:WorkerAdapter.Execute`. | Configuration under `~/.config/opencode` or `XDG_CONFIG_HOME`, with overrides such as `OPENCODE_CONFIG` and `OPENCODE_CONFIG_DIR`. Saved auth is under `~/.local/share/opencode` or `XDG_DATA_HOME`. The store is `auth.json` in legacy releases and can be `opencode.db` in newer releases. The selected provider may accept API-key variables such as `ANTHROPIC_API_KEY`. [OpenCode config](https://opencode.ai/docs/config/), [OpenCode CLI providers](https://opencode.ai/docs/cli/providers/). |
| Other binaries invoked by callers of the generic stdio adapter. `internal/executor/stdio/executor.go:NewFactory` and `StdioExecutor.Execute`. | The executable defines its own auth and config. Configure exact names for that named executor. |

## Decision

### Build the environment at the engine launch boundary

Engines get their own enforced allowlist. Follow the plugin precedent of
constructing a small ambient environment and then adding host-owned inputs.
The engine list has its own defaults and configuration. Plugin environment
mode, neutral context keys and declaration-gated plugin credentials have no
effect on engine admission.

The default non-credential runtime allowlist is:

| Inherited names | Use and reason for admission |
| --- | --- |
| `PATH` | Finds installed executables and interpreters used by launchers and tools. The value is an operator-controlled search path. It carries no authentication protocol and grants no extra file permission. Retain the existing Git path validation. |
| `TMPDIR` on Unix, `TEMP` and `TMP` on Windows | Select temporary storage for runtimes and tools. These are directory names and do not transfer file contents or grant access to the directory. |
| `LANG`, `LC_ALL`, and standard `LC_*` locale names | Keep text encoding and locale behavior predictable. Allow `LC_CTYPE`, `LC_COLLATE`, `LC_MESSAGES`, `LC_MONETARY`, `LC_NUMERIC`, `LC_TIME` and the standard platform locale categories `LC_ADDRESS`, `LC_IDENTIFICATION`, `LC_MEASUREMENT`, `LC_NAME`, `LC_PAPER` and `LC_TELEPHONE` by name. These choose formatting and language. |
| `TERM` | Describes terminal capabilities for output and terminal-aware tools. The value is a terminal type. |
| `SystemRoot` on Windows | Locates the Windows system directory for runtime startup. The value is an OS path. Match names case-insensitively on Windows, including `Path` / `PATH`. |

The runtime list copies only present values. The worker home and provider
credentials have their own rules below. XDG directories, engine config
selectors, proxy and trust settings require explicit admission. A runtime
variable is still operator input. Its name cannot establish that its contents
or a selected executable are trustworthy. Windows name selection is testable
independently of process launch. Windows running-work support remains outside this ADR under
ADR 0024 (`internal/executor/cliexec/launch_git_path_other.go:classifyLaunchNamespace`).
Go's Windows `os/exec.Cmd.Env` contract also adds ambient `SYSTEMROOT` when
missing. A future Windows launch path must account for that before promising
literal empty environments there.

### Use the worker account's native home

On self-managed hosts, pass the worker account's native `HOME` to the engine
for its login, configuration and session state (operator decision KB `b295c483`,
2026-12-07). Take the home from the worker's launch context. `USERPROFILE`
is the Windows home equivalent for environment selection. The engine can
read `~/.weft/auth.json` and any other file the worker
account can read, subject to any separately enforced sandbox. The Pig/Pi guard
continues to deny `~/.weft/workers`.

### Default provider credentials by adapter

KB `b295c483` limits each adapter's default credential variables to its own
provider's names. Select the defaults by adapter identity, including when an
executor uses a custom name or launcher binary.

| Adapter | Default provider credential names |
| --- | --- |
| Codex | `OPENAI_API_KEY`, `CODEX_API_KEY` |
| Claude | `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN` |
| Pi, including Pig configured with the Pi adapter | None. The adapter has no fixed model provider. Use the native login or opt in to the chosen provider's names. |
| OpenCode | `OPENCODE_API_KEY` for OpenCode's own service. Third-party model providers require opt-in. [OpenCode Console models](https://opencode.ai/docs/console/models/). |
| Generic stdio | None. The launched binary and its operator choose the provider. |

Use case-sensitive name matching on Unix and case-insensitive matching on
Windows, including for reserved names and duplicate detection. Provider
defaults and per-executor entries match whole names and accept no wildcards.
Reserved prefixes match the start of the name after the same platform case
normalization.

A named executor may provide `env_allowlist` as an exact replacement for the
inherited runtime and provider names. To opt in to more names, list them
alongside the defaults the executor should retain. Omission selects all the
defaults above. Every nonempty profile on a self-managed host passes the worker
account's native home. An explicit `[]` requests a literal empty process
environment, including omission of the home variable where an empty launch
is permitted. Reject nulls, invalid names, duplicates after platform
normalization, and reserved names at configuration load. A name with an empty
value is still present. Read values from a snapshot of the launch host's
environment. Resolve the names from the operator's executor catalogue outside
the task worktree. Task data, stage options, and
engine output cannot extend the list. Apply the same rules to ordinary launches,
native session start and resume, both placements, and callers using the generic
stdio executor.

Reserve ambient `WEFT_*` including worker, lease, task and operator credentials
and bootstrap or routing settings. Also reserve the current forge/Git push
credential, SSH-agent, askpass, Git config injection and repository-selector
names. Configuring a reserved name is an error. An operator who renames a
secret to an admitted variable is explicitly exposing it. Diagnostics can
name configuration keys and failures without printing environment values.

Construct the final environment from the admitted names and the launch inputs
explicitly produced by weft. The latter include verified Git guard values,
canonical `PWD` where used, an authorized `WEFT_TASK_TOKEN` when required,
and per-run directories supplied by the adapter. The Codex cache work can
supply absolute `GOCACHE` and `GOLANGCI_LINT_CACHE` paths through that last
channel. Ambient cache variables do not supply those run-owned paths. Limit
injections to defined fields, use host values on collisions, and never read a
task-supplied map of environment assignments.

Use a separate environment for host Git lookup and preflight. It must retain
the platform runtime and Git protections needed to verify the actual
workspace. Validate against the Git-relevant path and config view that the
engine will use, including an admitted home or XDG config path. Keep the
existing bounded validation, Git configuration verification and refusal
behavior. Never include a task token or model-provider secret in preflight or
an engine version probe. Resolve the engine executable on the host under the
existing binary/PATH checks and launch it with the selected child environment.
Give version probes only the approved runtime names they need for startup.

Empty is a special case for the **whole child environment**. A repo-free
invocation that requires no launch injection can run with zero entries
after host preflight. For a Git workspace requiring the existing push guard,
or an invocation requiring task authority or run-owned paths, refuse an
incompatible empty list before starting the engine and name the missing
requirement. Do not strip a required safeguard, insert a hidden variable, or
fall back to inheritance. On supported platforms always pass an explicit
environment to the process launcher.

### Delegate only the authority the engine needs

An engine receives `WEFT_TASK_TOKEN` only for an invocation explicitly bound
to provider-authorized engine-side task access. The provider must validate
issuer, audience, tenant and project scope as applicable, one task, executing
subject, permitted operations and expiry. For direct authoring under ADR 0001
Amendment 4, the minimum scope is read and self-claim of that task, using the bound author
identity. This includes a pre-claim grant through an authorized `weft auth
exec` invocation, as recorded in KB `ebb6e5a4`. The provider must authorize
the requested scope and subject from trusted caller state. The CLI flags are
requests for that scope.

When a lease delegates authority, tie it to that acquisition and reject use
outside its live authority and expiry. A direct pre-claim grant has its own
short expiry. A task credential grants neither lease renewal nor terminal
reporting, cross-task or cross-principal access, design approval, release
operations, forge access or model-provider access. Additional task operations
require explicit provider authorization and a demonstrated invocation need.
Runner-owned artifact storage, review and lifecycle effects follow ADR 0023.
Those effects require no engine token. The OSS fleet can continue to use
worker-local engine login and omit provider task tokens under ADR 0025 and
KB `6cd2cb58`.

Inject a credential only from the bound invocation after preflight. Keep
its value out of argv, prompts, ordinary JSON, checkpoints, logs, and artifact
or session handoff. If access is required and the provider grant is unavailable
or refused, fail that access path without using operator or worker credentials
as a fallback. The engine and descendants that inherit its environment can see
the token. Scope, expiry and provider checks bound what a copied token can do.
`weft auth exec` is a separate operator-initiated launch path. Its issuance
model is relevant here, while its general ambient environment behavior does not
define or bypass the policy for weft-launched task engines.

### Define path authority and identify its enforcement

| Paths | Intended access and boundary |
| --- | --- |
| Provisioned worktree and declared stage inputs | Read task inputs and source. Write authorized source changes in implementation stages and declared output files under `.weft/artifacts/`. Weft chooses the working directory. Its artifact collector enforces its own declared-path read boundary and passes bounded snapshots to the plugin. [ADR 0023](0023-engine-artifact-write-authority.md). |
| Managed Git metadata | Permit the local commits the run requires. In default Codex workspace-write mode, `internal/executor/codex/workspace.go:managedWorkspaceArgs` passes specific extra writable roots to Codex. `managedGitRoots` derives the linked worktree Git directory, shared object store, and branch-ref and branch-reflog directories, validating the grants against the source and protected user state. These are settings for Codex's own sandbox. They establish no generic host read restriction. |
| Engine login and configuration, installed tooling, per-run temp/cache and retained session paths | Read native engine state and tools needed for the invocation. Permit writes needed for session state, login refresh and task scratch under the chosen engine profile. Give a restricted runner only the required paths and permissions. |
| Operator weft state, including `~/.weft/auth.json`, `~/.weft/workers`, and other tasks' workspaces, runtime state and credentials | Outside task authority. KB `7218e44b` kept `~/.weft/auth.json` readable in guarded Pi pending scoped credentials. The guarded-Pi control checks that policy and probes the workers denial (`tools/check-guarded-pi/control.go:observePolicy`, `tools/check-guarded-pi/helper.go:insideRun`). |

Weft can enforce the initial environment and the files it opens for artifact
ingestion. Host filesystem permissions and any actual sandbox or container
policy determine which paths the engine and its descendants may open.
Environment filtering, an engine's working directory, and cooperative Git
settings cannot hide same-user credential files or prohibit all pushes.
An engine's process reports or a successful launch check do not establish
filesystem confinement. KB `206e9033` identifies a static binary in a scratch
container with controlled mounts and execution as the credible cloud
enforcement anchor. Report the actual cloud restrictions and evidence for
that placement. OSS host observations establish the specific launch and
collection checks the host performed.

KB `154bacac` defers wiring or deleting the credential scan until after OSS
launch. `core/executor/runtime.go:RunnerRuntime.SetSecurityPolicy` has no
production caller, `core/executor/runtime_cleanup.go:RunnerRuntime.verifyCredentials`
returns without scanning when the policy is nil, and
`core/executor/credentials.go:SecurityPolicy.CredentialEnvVars` has no
production caller. `core/executor/credential_scan.go:VerifyNoCredentials`
provides no active assurance in this execution path.
[Executor run outcomes](../architecture/executor-run-outcomes.md#the-credential-scan-machinery-is-entirely-unwired).

## Consequences

Operators can review the names a launch inherits and deliberately configure
different executors for different models or wrappers. Previously implicit
third-party auth, config, proxy or tool settings may need named entries. The
engine can use any admitted provider credential, and its descendants may
inherit that credential. A distinct OS identity or enforced sandbox with
selected mounts is a possible future opt-in for filesystem separation.

A successful default probe establishes the initial environment seen by the
process.
For a token-free invocation it must exclude ambient weft credentials even
when the test home contains a fake weft login file. Test the explicit token
path separately, and preserve the installer and launcher's existing distinction
between Windows binaries and supported Windows execution.

Follow-up verification must cover the literal empty case using a native child,
guarded Git refusal for an incompatible empty profile, the native home, each
adapter's default credentials and opt-in names, real executable resolution
via `PATH`, and separate host preflight inputs. A fake provider can prove
binding, expiry and refusal tests.
An environment probe does not certify that home files are unreadable. A
filesystem isolation claim needs a separate read/write probe in the runtime
that enforces that policy.

## Alternatives considered

- **Use a separate engine home under the same OS account.** This requires reprovisioning logins while files under the native home remain readable to that account.
- **Default to a distinct OS identity or an enforced sandbox with selected mounts.** This requires separate runtime and login provisioning and changes existing self-managed setups.
- **Require opt-in for every model-provider credential.** This adds setup for the adapters' own environment-backed logins.
- **Extend the removal list.** This still forwards newly introduced names
  until the launcher learns to remove them.
- **Reuse the plugin list and observe mode.** That includes plugin boot,
  runtime and routing concerns. Observe mode permits ambient inheritance where
  this contract requires enforcement.
- **Broaden the delegated credential for runner-owned effects.** This puts
  review, storage and lifecycle authority back in the engine and weakens
  independent approval and provider fencing.
- **Wait for filesystem isolation to filter the environment.** This leaves
  avoidable credential inheritance in place on self-managed hosts.
