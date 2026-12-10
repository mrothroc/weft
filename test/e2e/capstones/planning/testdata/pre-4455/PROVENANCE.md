# Pre-4455 planning store

`store/` is the `.weft` directory a pre-4455 weft release wrote. The
`grandfathered_claim_after_upgrade` arm of `TestPLCapstone`
(`pl_capstone_helpers_test.go`, `plUpgrade`) restores it into a fresh CLI
fixture and upgrades it with the current binary.

- Source commit: `c8af46cd773ebf7164342dcfa05a3ac2eaff29c6` (2026-11-21), the
  last revision before release-check history was recorded at claim time.
- Builder: the capstone's former `plBuildPre4455` helper, run once at commit
  `a01c5d2a8` (2026-11-27), while the source commit was still in history. It
  archived the source commit into scratch with `git archive --format=tar`, built
  `cmd/weft-local` with `internal/scripts/development-go-build` and
  `-ldflags "-X main.Version=0.0.0-pre4455-c8af46cd"`, then built `cmd/weft`
  through the former `e2ehost.BuildHistorical` (removed with this change) with `-X internal/cli.Version=0.0.0-pre4455-c8af46cd`
  and the source commit as `internal/mcp.developmentBuildRevision`, using
  `GOWORK=auto GOPROXY=off CGO_ENABLED=0`.
- Scenario, with that binary in an `e2eutil.NewCLIFixture` root:
  1. `init`;
  2. `projects create --name "Planning capstone"`;
  3. `releases create --name "Planning release" --status planned`;
  4. `epics create --name "Original release plan"`;
  5. `journeys create --name "Read the original release roster"`;
  6. `tasks create` with the title `Show the original release roster` (the
     capstone's `plTaskArgs`);
  7. `releases update --status in_progress`;
  8. `tasks claim --agent-id planning-fixture-agent`.

  The task was confirmed `claimed` by that agent in that release, and the
  fixture root's `.weft` directory was copied as `store/`, keeping only what the
  upgrade reads: the store and the project configuration. The fixture's caches
  under `private/` were not copied, since the upgrade uses a fresh plugin cache.
  The seeded `workflows/default.yaml` was not kept either. The upgrade
  assertions do not read it, the current `init` writes its own, and the old
  copy's text named a product outside this repository.
- Contents:
  - `store/sdlc.db` sha256 `9665fbffedc7d59f1928c3b8c70ca3ad528debc923739bfdd8ee3d317f586aef`
  - `store/config.json` sha256 `ca3d163bab055381827226140568f3bef7eaac187cebd76878e0b63e9e442356`

  No file names the generating fixture's path, so the store restores anywhere.
- Why it is kept: the arm proves the current storage upgrade grandfathers a
  claim made before release checks were recorded. That needs a store written by
  the old release, and the history before the publication cut is not in a
  clone, so the store stands in for rebuilding that release. The test reads
  the task, project and release IDs from this store at run time.
