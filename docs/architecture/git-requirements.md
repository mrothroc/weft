# Git requirements and invocation inventory

The supported minimum is owned by `core/gitcompat.MinimumVersion` and rendered
in [README](../../README.md#installation) and [CONTRIBUTING](../../CONTRIBUTING.md#prerequisites).
The highest hard floor is Git 2.36.0: `worktree list --porcelain -z` in
`core/executor/workspace_worktree.go` needs NUL-terminated worktree records.
The managed workspace helpers, external-effect snapshot/graph reader, engine
launch preparation and workspace binding check the selected executable before
using their Git 2.31–2.36 features. CLI, MCP, daemon and ad hoc consumers share
these helpers. Older Git may happen to work elsewhere but is unsupported.
Absent/unrunnable Git retains each caller's existing policy; engine launch refuses.

The check probes once per process per resolved absolute path and stat identity
(device, inode, size, mtime), including accepted and refused versions. Caching
refusals prevents repeated subprocesses for an unchanged unsupported installation.
Changes of path or file identity trigger another bounded probe. No executable
authenticity or adversarial replacement guarantee is implied by this cache.

## Sources and hard floors

This inventory promotes the task's production-code sweep (`.pi-work/sweep/SWEEP.md`).
Paths below are relative to the repository root; filenames stand in for repeated
wrapper callers. RelNotes citations use `Documentation/RelNotes/<version>.adoc`
in the inspected Git source (the corresponding historical tags use `.txt`).
Documentation-at-tag citations identify the file and compared versions directly.
“By” is an evidenced upper bound on introduction, sufficient to establish that the
feature is covered by the minimum; it does not claim the exact introduction release.

| Production family / owner | Commands or environment (all operational variants) | Highest hard floor and source |
|---|---|---|
| `core/executor/workspace_worktree.go`: registration | `worktree list --porcelain -z` | **2.36.0**, RelNotes `2.36.0.adoc:110–112` |
| `workspace_worktree_lock.go`, `workspace_inspection.go`, graph identity, `internal/workspacebinding/bindings.go` | `rev-parse --path-format=absolute --git-common-dir`, `--git-path objects/info/grafts/shallow`; inspection also requests `--show-toplevel`, commit refs and `--symbolic-full-name HEAD` | 2.31.0, RelNotes `2.31.0.adoc:39`, `2.32.0.adoc:389` |
| `workspace_external_effect.go`: isolated snapshot (object reads null all three configuration selectors; the advertisement read keeps the operator's and sets only the prompt, SSH and protocol variables) | `GIT_CONFIG_SYSTEM`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_NOSYSTEM`, `GIT_TERMINAL_PROMPT`, `GIT_ASKPASS`, `SSH_ASKPASS`, `GIT_SSH_COMMAND`, `GIT_ALLOW_PROTOCOL` | 2.32.0, RelNotes `2.32.0.adoc:88–92`; prompt/SSH command 2.3.0 (`2.3.0.adoc:27,65`); protocol allowlist by 2.7.0 (`git.txt` absent at v2.6.0, present at v2.7.0) |
| `internal/executor/cliexec/launch_git*.go`: discovery/config/verification | `rev-parse --absolute-git-dir`, `config --get-all weft.launchProbe`, `remote`, `remote get-url --push --all`, `--version`; `GIT_CONFIG_COUNT/KEY_n/VALUE_n` | 2.31.0, RelNotes `2.31.0.adoc:126–130`; absolute-git-dir by 2.31.0 (`git-rev-parse.txt` at v2.31.0); get-url 2.7.0 (`2.7.0.adoc:13`) |
| `workspace_external_effect_graph.go`: format/shallow/config | `rev-parse --show-object-format`, `--is-shallow-repository`, `config --includes --local --list` | 2.25.0, `git-rev-parse.txt` absent at v2.24.0, present at v2.25.0; shallow 2.15.0 (`2.15.0.adoc:87`); includes predates 2.25 |
| graph reader: object inventory/integrity/traversal | `--no-replace-objects`, `GIT_NO_REPLACE_OBJECTS`, `cat-file --batch-all-objects --batch-check=%(objectname)`, `cat-file -e <oid>`, `fsck --full --strict --no-reflogs --no-dangling --no-progress` (plus `--no-references` only from `gitcompat.FsckReferencesSwitchVersion`, 2.50.0: `git-fsck.adoc` lacks the switch at v2.49.0 and documents it at v2.50.0; it is never sent to an older Git; a refused check on the attributed repository is repeated once under the common-directory lock, see runner-contract.md § Configured external reference observations), `rev-list --objects --no-object-names <oid> --` | 2.23.0 (`--no-object-names`, `2.23.0.adoc:74`); batch-all 2.6.0 (`2.6.0.adoc:31`), batch format 1.8.4 (`1.8.4.adoc:116`), `cat-file -e` by 2.0.0 (`git-cat-file.txt` at v2.0.0), no-dangling 1.7.10 (`1.7.10.adoc:99`), no-replace 1.6.6 (`1.6.6.adoc:135`); remaining switches documented by v2.23.0 in `git-fsck.txt` |
| graph reader: checked census and owned objects | `show-index --object-format=<format>`, `for-each-ref --format=%(objectname)`, `ls-tree -r -t -z <tree> --`, `cat-file --batch`. Local census and checkout reads disable commit-graph and multi-pack-index shortcuts. | By 2.36.0 (pack-index format selection in [`builtin/show-index.c` at v2.36.0](https://github.com/git/git/blob/v2.36.0/builtin/show-index.c); ref, tree and batch commands documented by that version) |
| managed inspection: reference storage | `config --default files --get extensions.refStorage` | 2.18.0 (`2.18.0.adoc:62`); unknown key defaults to files |
| worktree provision/cleanup | `worktree add -b <branch> -- <dir> [base]`, `worktree remove --force -- <dir>` | By 2.18.0 (`git-worktree.txt` at v2.18.0); add existed by 2.7.0 (`2.7.0.adoc:25`), remove mentioned at `2.18.0.adoc:386` |
| Completed result branch removal | `update-ref --stdin -z` with `start`, `option no-deref`, `verify`, `delete`, `prepare`, `commit` | Covered by 2.36.0 (`Documentation/git-update-ref.txt` at v2.36.0). Checkout detection uses the worktree listing and inspects rebase and bisect marker files in the verified administrative directory. |
| core clone/patch/dehydration | `clone [--depth=1] [--branch b] -- url dir`, `apply -- patch`, `add --intent-to-add .`, `diff --binary HEAD` | By 2.0.0 (`git-clone.txt`, `git-apply.txt`, `git-add.txt`, `git-diff.txt` at v2.0.0); intent-to-add is not assumed pre-1.5 |
| source/result/manifest helpers | `rev-parse --verify [-q] refs`, `symbolic-ref -q HEAD`, `merge-base --is-ancestor`, `reflog show --format=%H`, `status --porcelain [--untracked-files=all]`, `rev-parse --show-toplevel` | 1.8.0 (`--is-ancestor`, `1.8.0.adoc:73`); other forms documented by v1.8.0 in `git-rev-parse.txt`, `git-symbolic-ref.txt`, `git-reflog.txt`, `git-status.txt` |
| external destinations/ref observer | `remote`, `remote get-url [--push] --all`, `config --null --get-regexp`, `-c http.followRedirects=false ls-remote --refs -- dest` under the operator's system and global configuration and credential helpers, prompts disabled; advertised names are checked in process against `check-ref-format`'s rules, with no per-ref subprocess | By 2.12.0 (`http.followRedirects`, [config.txt at v2.12.0](https://github.com/git/git/blob/v2.12.0/Documentation/config.txt)); get-url 2.7.0 (`2.7.0.adoc:13`); remaining forms documented by v2.12.0 in `git-remote.txt`, `git-config.txt`, `git-ls-remote.txt` |
| plugin `gitutil`: gitstate | `rev-parse --abbrev-ref HEAD`, `--abbrev-ref --symbolic-full-name @{u}`, `status --porcelain`, `rev-list --left-right --count @{u}...HEAD` | By 2.0.0 (`git-rev-parse.txt`, `git-status.txt`, `git-rev-list.txt` at v2.0.0) |
| plugin acceptance/stochastic/managed interval/runevidence | `diff --name-only base...HEAD` / `base..head`, `diff [--cached] [--stat/-U2/--name-only]`, `ls-files --others --exclude-standard`, `rev-parse --git-dir`, `rev-parse --verify --quiet candidate`, `rev-parse base^{tree} head^{tree}` | By 2.0.0 (`git-diff.txt`, `git-ls-files.txt`, `git-rev-parse.txt` at v2.0.0) |
| plugin `releasecode.Git` | `rev-parse --verify HEAD`, `status --porcelain --untracked-files=all`, `ls-tree -z commit -- path`, `cat-file blob commit:path` | By 2.0.0 (`git-rev-parse.txt`, `git-status.txt`, `git-ls-tree.txt`, `git-cat-file.txt` at v2.0.0) |
| plugin docregions / verification packages | `ls-files -z --cached [--others --exclude-standard] -- *.md`; `diff --name-only -z --no-renames base --`, `ls-files --others --exclude-standard -z --` | By 2.8.0 (`git-ls-files.txt`, `git-diff.txt` at v2.8.0; sweep used 2.8.0 for no-renames) |
| plugin `handlers_code.go` common-dir lookup | `rev-parse --git-common-dir` | By 2.8.0 (RelNotes `2.8.0.adoc:384` describes existing behavior) |
| host `runtimepath`, `daemon_worker_workspace` | `rev-parse --show-toplevel` | By 1.8.0 (`git-rev-parse.txt` at v1.8.0) |
| MCP `daemon_apply.runGit`, patch event client | `rev-parse --show-toplevel`, `status --porcelain -uno`, `apply [--stat --summary] -`, `diff --name-only` | By 2.0.0 (`git-rev-parse.txt`, `git-status.txt`, `git-apply.txt`, `git-diff.txt` at v2.0.0) |
| MCP stale binary provenance | `--no-optional-locks -C root rev-parse HEAD --show-toplevel`, linked build and removal use `--path-format=absolute --git-dir --git-common-dir`, `--absolute-git-dir`, `symbolic-ref -q HEAD`, `show-ref --verify` | 2.31.0 for absolute paths, as in workspace binding above. Transport denial also covers Git without lazy-fetch suppression. |
| `core/gitcompat`: compatibility probe | `--version` | Predates all hard floors (`git.txt` at v1.5.0) |

## Graceful fallbacks above the minimum

| Feature | Upstream boundary and source | Older Git behavior |
|---|---|---|
| `GIT_NO_LAZY_FETCH` in graph reads and discard evidence | 2.45.0, `git.txt` absent at v2.44.0, present at v2.45.0. Flag noted at RelNotes `2.45.0.adoc:120`. | Graph reads refuse partial-clone/promisor repositories before object enumeration on all supported versions. Discard evidence refuses these repositories on Git older than 2.45 and runs locally with lazy fetch disabled on Git 2.45 and later. This is a mitigation, not a reason to raise the floor. |
| Empty `remote.<name>.pushurl` reset | 2.46.0, `Documentation/config/remote.txt` at v2.46.0 | Reset-then-deny B falls back to deny-only A on a semantic mismatch, rechecks all destinations and refuses if unsafe. [Runner contract](runner-contract.md#cooperative-engine-launch-safeguards). |

No B/A logic, lazy-fetch environment or partial-clone refusal is changed by the
minimum check. Counted config (2.31) and system/global config isolation (2.32) are
hard requirements already covered by 2.36.

## Private remote advertisements

Headless and daemon runs need a noninteractive or pre-authenticated helper
in system or global Git configuration for private HTTPS remotes. Git
configuration specific to the source repository is outside the advertisement
reader. For SSH, use an authorized key that works with BatchMode.

An unreadable baseline refuses before engine launch.
`remote_baseline_authentication_failed` identifies the remote and asks the
operator to configure a credential helper or an authorized SSH key and verify
noninteractive access. `remote_baseline_unreadable` identifies other remote
advertisement failures and gives guidance for reachability, the observation
budget, or checking read access.
When classified, the cause appears in the evidence as `ErrorClass`, in escalation
metadata as `external_effect_error_class`, and in the diagnostic and ad hoc CLI
output as `error_class=` with one of `deadline`, `invalid_advertisement`,
`authentication`, `network`, `redirect_refused`, `redirect_policy_unavailable`,
or `output_limit`.

The observer enumerates the chain with the selected Git's scoped config listing,
URL resolution and credential plumbing. The Git minimum above covers these
commands. A proven chain of named or absolute-path helpers with ordinary
arguments receives the original get and store requests. The observer blocks
erase for that chain. A chain with an inline `!` helper uses stock Git because
a wrapper changes the shell launcher context. A named or absolute-path helper
with launcher-dependent or unproven arguments, including expansions of `$0`,
also uses stock Git. The guard accepts plain executable names or absolute paths
with simple bare arguments, literal quoted arguments, or simple `~/path`
arguments. Other forms are treated conservatively because shell evaluation may
depend on the launch environment. Unproven credential contexts, such as proxy,
client-certificate or URL-scoped redirect contexts, also use stock Git. These
stock paths may erase a credential on rejection. Prefer a named or absolute-path
helper with ordinary arguments for erase prevention. Put credential values in
the helper's store rather than in URLs or helper command arguments.

Apple Git can list a bundled Xcode or Command Line Tools config before the
operator's system file with scope `unknown`. The observer identifies it by
matching the reported config origin to the toolchain of the Git executable
in use. In the temporary observer config, a system-level empty helper
resets the bundled helper list. The observer then replays the bundled
helpers ahead of the operator's system and global helpers. Other bundled
settings keep their native scope. An unattributed origin or a bundled
credential setting whose ordering cannot be preserved uses stock Git.

## Development-only tools

These are inventoried but do not introduce a higher runtime requirement.
`lint-skill-topics`, `lint-docs-vocab`, `lint-oss-product-refs` use `ls-files -z`;
`lint-core-purity` uses `rev-parse --short HEAD`. `audit-doc-invocations` uses
`show ref:path` (all documented by
v2.0.0 in the respective `git-*.txt`). `verify-generated` uses `--no-optional-locks`
and `GIT_OPTIONAL_LOCKS=0` (2.15), isolated config (2.32), `rev-parse`,
`ls-files --stage/-z/--cached/--others/--exclude-standard`, `init --template= -q`,
`config`, `update-ref --no-deref`, `update-index -z --index-info`, `read-tree`,
`cat-file --batch`; its selftests also `add -A`, `commit --allow-empty -qm`,
`diff --quiet HEAD --`. Remaining forms are documented by v2.0.0 in their
respective manuals. Test-only repository builders and fakes are not production
invocations. Historical docs: [Git source tags](https://github.com/git/git/tags).
