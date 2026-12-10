# Installed asset freshness

`weft install --check-assets --client claude-code --scope user` checks managed
skills and slash commands. Project scope is also supported. It is read-only
with respect to client directories and their managed index. Ordinary plugin
discovery can materialize, update, and prune `~/.weft/cache/bundled-plugins-v2`
(or the `-v2` sibling of `WEFT_BUNDLED_PLUGIN_CACHE`). It does not read or render `.claude.json`.

## Contract and limits

Output contains executable identity, build version/revision, discovery project,
selected plugin origins/versions, index version, sorted findings, and counts.
Success means **managed assets match this binary's active plugin sources**.
It does not establish repository or latest-release currency: a stale binary
can agree with equally stale assets. See [host-binary-staleness.md](host-binary-staleness.md).

Repository currency is not in scope of this command. Nothing republishes the
host on merge (tag-only publication; see host-binary-staleness.md), so "current
with the repository" is not a property of the binary that is running. An
operator who deliberately runs an older host is not in a defect state.

After flag validation, and before discovery, the check prints one scope line
next to `comparison=`. It is a statement of what the command's subject is, not
an outcome, so it is present on every later path, including index absence,
empty index, drift, and a discovery error. Invalid invocation returns before
that line and does not print it.

`reference=binary-active-plugins` names the reference actually used. It is the
active plugin sources visible to this process, not an independent currency
reference. `provenance=this-process` says that reference comes from the binary
running the check. `currency=not_evaluated` with `reason=not_in_scope` is
permanent: the command does not ask whether assets match the repository or a
release, and it does not attempt a network probe. That field is not `result=`
and is never a pass. `binary_stamp=present` when build info carries a non-empty VCS revision;
`binary_stamp=absent` otherwise, including a present-but-empty revision.
This is automatic Go VCS evidence, not the development linker identity.
Development make builds omit automatic evidence for linked/file-marker checkouts,
so this command reports revision `unknown` and `binary_stamp=absent` there.
Ordinary clones retain it. Asset comparisons and exit mapping are unchanged.
Stamp does not change the exit or `result=`.

A script that reads only `result=IN_SYNC` can still treat exit 0 as repository
currency. Closing that residual means renaming the result token or changing
the exit, which is a contract decision this command does not make.
Asset aggregation uses non-disabled discovered bundles, including asset bundles
whose runtime components are superseded. This differs from runtime ownership.
Strict discovery errors fail the check instead of silently dropping a source.

| Exit | Meaning |
| --- | --- |
| 0 | Present, nonempty index; managed content matches selected rendered sources |
| 1 | STALE, MISSING, NEW, OBSOLETE, DRIFT, or unmanaged destination CONFLICT |
| 2 | Invalid invocation, unreadable/malformed index/source, discovery/aggregation error, or unexpected SKIPPED coverage |
| 3 | INDEX_ABSENT (index file absent) or EMPTY_INDEX (present with no entries) |

Claude Code supports both asset classes; its planner currently produces no
`Skipped` entries. There is no speculative exit 4. Unmanaged entries are
informational and never adopted or touched. A flat `.md` file is labelled
legacy layout, not assumed to belong to weft. `--all`, `--force`, `--dry-run`,
and `--install-db` cannot be combined with the check; only `--client claude-code`
is supported. `--accept-namespace` is an explicit per-run aggregation choice.
Evaluation errors take precedence over index status; absent/empty indexes take
precedence over discrepancies. Neither an empty write/removal plan nor merely
having a managed index certifies freshness: a drift-only plan has no writes.

## Propagation and ownership

Repository skill Markdown and manifest metadata under `plugins/weft-sdlc/`,
`plugins/weft-platform/`, and `plugins/weft-local/` supply assets. Host embeds
and staged bundled packages distribute those sources; changing source files
alone does not refresh an already-installed binary or client directory.
`internal/cli/install_assets.go:loadActivePluginBundles` resolves configuration
and calls ordinary `plugin.DiscoverAll`. `assets.Aggregate` resolves the bundle
set. `claudeCodeInstaller.PlanAssets` renders manifest-normalized frontmatter,
source bodies, and provenance markers into `.claude/skills/<stem>/SKILL.md`
and commands into `.claude/commands/<command>.md`. Explicit installation calls
`ApplyAssets`, then persists full rendered-byte hashes and source identities in
`.claude/.weft-managed-index.json`. The short provenance hash is a rendering
marker; use the index's full-file hash to detect edits.

Host-inferred post-change refresh already lives in
`internal/cli/plugin_asset_sync.go` (`runPostChangeAssetSync`,
`syncAssetsForConfiguredClients`). It refreshes previously configured clients,
reports changes, preserves drift, and honors `install.auto_sync_disabled` and
`--no-sync-assets`. This task preserves that mechanism. No plugin-declared
refresh hooks or agent edits of operator directories are added.

`internal/install` owns index presence, filesystem classification, and unmanaged
inventory; it has no Cobra or process-exit dependency. `internal/cli` owns flags,
discovery, identity reporting, and exit mapping. The presence primitive reads
content and presence together; the old reader retains missing-to-empty behavior
for first installation. The check never calls `ApplyAssets` or MCP registration.

## Exit-token migration (2026-09-21)

`weft install --check-assets` no longer prints `NOT_INSTALLED` when the managed
index file is absent. That token is `INDEX_ABSENT`. `weft plugin check` no longer
prints `NOT_INSTALLED` when a named plugin is not discovered. That token is
`PLUGIN_ABSENT`. Exit codes did not change: both refusals are still exit 3.
`EMPTY_INDEX` is unchanged.

The failure mode for an unmigrated script is silence. A matcher for the old token
stops matching and does not error. Neither new token contains `NOT_INSTALLED` as
a substring, so a search of operator scripts cannot partially match one surface
and miss the other.

To find the old pattern in your own scripts:

```sh
grep -n NOT_INSTALLED path/to/your/scripts
```

Any hit is an unmigrated matcher. A hit on `INDEX_ABSENT` or `PLUGIN_ABSENT` is
the new contract. A script that matches the old token as a substring will not
match either new token. That is intentional. This section is the migration note:
it is the only committed place the old token remains, so operators can search for
the word their scripts still use.

## Known sibling defect, unchanged

`weft install --client claude-code --scope user --dry-run` renders the complete
client configuration. The operator's 2026-09-20 measurement was **7,777 output
lines: 7,776 containing the `.claude.json` rendering (project history, costs,
session IDs, telemetry flags), followed by one asset-plan line**. This is a
privacy-relevant usability defect in a sibling surface. **This task did not fix
it.** `--check-assets` bypasses that surface; existing dry-run also retains its
non-scriptable freshness exit behavior.

## Installed-copy evidence and operator recovery

As measured on 2026-09-20, the operator's installed `agent-dispatch-burndown/SKILL.md`
is 11,712 bytes (reported mtime Sep 17 18:13), and whitespace-normalized searches
for `gate-enforced`, `retroactive primer`, and `waiver path` return zero matches.
The named retraction is already present. No new real-home remediation or consent
history is claimed. No operator assets were modified for this task.

The operator may run a freshly reviewed binary from the intended project:

```sh
/absolute/path/to/reviewed/weft install --check-assets --client claude-code --scope user
/absolute/path/to/reviewed/weft install --client claude-code --scope user
/absolute/path/to/reviewed/weft install --check-assets --client claude-code --scope user
```

The middle command also updates MCP registration and can prune obsolete managed
assets. Review the findings first. Ordinary install preserves user edits;
resolve drift explicitly rather than adding `--force` reflexively. Verify the
installed copy, not just source:

```sh
python3 - <<'PYVERIFY'
import pathlib
p = pathlib.Path.home() / '.claude/skills/agent-dispatch-burndown/SKILL.md'
text = ' '.join(p.read_text().lower().split())
phrases = ('gate-enforced', 'retroactive primer', 'waiver path')
assert all(phrase not in text for phrase in phrases), 'retired text remains'
print(str(p) + ': retired text absent')
PYVERIFY
```

Hermetic tests set HOME to a fixture and prove absent-index failure, source
staleness, drift, missing files, collisions, removals, and informational unmanaged
entries. The CLI test installs embedded content into fixture HOME and checks the
installed burndown bytes. The mutation exercise introduces the retired assurance
into a fixture installed copy, updates its recorded hash to represent an old
managed installation, observes STALE/exit 1, then runs normal install and observes
zero retired phrases and IN_SYNC/exit 0. Separate drift and absent-index arms,
and deliberately broken stale/absence guards, are rebuilt and restored by copy.

## Dated 23-skill audit (2026-09-20)

Instrument: read the operator index, recompute SHA-256 over every installed file,
then use the production `assets.Aggregate` and `renderClaudeCodeSkill` functions
to compare full rendered bytes against repository sources. `git grep` locates
manifest declarations; each manifest's path resolves its source body. Compared
plugin set: this checkout's `weft-platform`, `weft-sdlc`, and `weft-local`
manifest bundles, not the stale installed executable's embed. The three external
skills have no OSS counterpart and are **not audited**. The reviewer's active
project discovery baseline also excludes `weft-review` and reports its installed
skill as obsolete; that is not evidence about the external source's content.

All 26 managed files (23 skills and three commands) match their recorded index
hashes. Among the 20 repository-backed skills, 14 match rendered source and six
are stale. Normalized frontmatter and provenance insertion are intentional
source-to-install transformations; raw Markdown comparison would mislabel them.
There are no additional intentional residual rendered-byte divergences.

| Installed source | Disk matches index | Repository source path (within plugin) | Disposition |
| --- | --- | --- | --- |
| weft-sdlc/agent-dispatch-burndown | true | skills/agent-dispatch-burndown.md | matches rendered source |
| weft-sdlc/anti-patterns | true | skills/anti-patterns.md | matches rendered source |
| weft-sdlc/brainstorming | true | skills/brainstorming.md | matches rendered source |
| weft-sdlc/code-review-burndown | true | skills/code-review-burndown.md | matches rendered source |
| weft-sdlc/coordinator-task-discipline | true | skills/coordinator-task-discipline.md | matches rendered source |
| weft-platform/custom-workflow | true | skills/custom-workflow.md | matches rendered source |
| weft-sdlc/deploy-ceremony | true | skills/deploy-ceremony.md | DEFECT: stale rendered content |
| weft-sdlc/deploy-verification | true | skills/deploy-verification.md | matches rendered source |
| weft-local/doc-currency | true | skills/doc-currency.md | matches rendered source |
| weft-platform/gate-authoring | true | skills/gate-authoring.md | DEFECT: stale rendered content |
| weft-sdlc/objective-verification | true | skills/objective-verification.md | matches rendered source |
| weft-sdlc/plan-breakdown | true | skills/plan-breakdown.md | DEFECT: stale rendered content |
| weft-sdlc/plan-review-burndown | true | skills/plan-review-burndown.md | DEFECT: stale rendered content |
| weft-sdlc/plan-structure | true | skills/plan-structure.md | matches rendered source |
| weft-platform/plugin-authoring | true | skills/plugin-authoring.md | DEFECT: stale rendered content |
| weft-sdlc/systematic-debugging | true | skills/systematic-debugging.md | matches rendered source |
| weft-sdlc/tdd-cycle | true | skills/tdd-cycle.md | matches rendered source |
| weft-sdlc/test-verification-burndown | true | skills/test-verification-burndown.md | matches rendered source |
| weft-sdlc/walking-skeleton-vs-spike | true | skills/walking-skeleton-vs-spike.md | matches rendered source |
| two skills of another installed plugin | true | — | source not present in this checkout — not audited |
| weft-review/weft-review-gates | true | — | source not present in this checkout — not audited |
| weft-local/weft-sdlc-workflow | true | skills/sdlc.md | DEFECT: stale rendered content |

Each of the six rendered-byte differences is a defect awaiting operator refresh:

- `deploy-ceremony`: missing provider-specific `release_id` support caveats.
- `gate-authoring`: stale gate metadata semantics, static declaration versus
  handler distinction, and script-runner protocol/output contract.
- `plan-breakdown`: missing provider-specific plan-review `root` wording (that wording has since been removed).
- `plan-review-burndown`: same missing distinction in three command examples.
- `plugin-authoring`: stale `bundle.gates` description conflates inventory and runtime behavior.
- `weft-sdlc-workflow`: missing the same plan-review `root` wording.

Unmanaged entries were enumerated separately, with no mutations:

| Entry | Finding and disposition |
| --- | --- |
| `runpod-serverless/` | Operator-owned, unmanaged; informational, not a defect attributed to weft |
| `weft-cli.md` | Legacy flat skill, 7,253 bytes, reported mtime Mar 21; predates PR #175's directory layout. Outside the index, so refresh cannot update it. The operator reports Claude Code still loads it as `weft-cli`; a live freshness-coverage defect. Reported by the new inventory, never deleted; disposition belongs to the operator |
