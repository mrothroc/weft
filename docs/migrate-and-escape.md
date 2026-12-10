# Export and import: moving your data between stores

weft never holds your data hostage. Your entire work graph — projects,
releases, epics, journeys, tasks, designs, decisions, dependencies, knowledge
relationships, work logs, and escalations — can be dumped to a single open,
versioned JSON file and loaded into another weft store at any time: another
checkout, a fresh store, or a store owned by a different storage provider.

There is no live pipe and no lock-in: moving data is two ordinary, decoupled
invocations, `weft export` against the source store and `weft import` against the
target.

For the on-the-wire file format itself (every entity, every field, the version
rule), see [architecture/interchange-format.md](architecture/interchange-format.md).

## The two commands

```bash
# Dump the active store to a portable interchange file.
weft export --output mydata.interchange.json

# Load an interchange file into the active store, minting FRESH ids.
weft import --file mydata.interchange.json
```

`export` requires `--output` (a writable file path). `import` requires `--file`
(a readable interchange file). Both are operator-driven local CLI operations:
the path is whatever you can read/write (`~/dump.json`, `/tmp/x.json`,
`./out.json`) — it is not confined to a sandbox.

`export` prints a per-entity `counts` map and a total `exported` count. `import`
prints an `imported` count and a `source_to_target` map (every original id → the
fresh id it was given in the target store).

## Fresh IDs, always

**Import always mints brand-new target IDs.** It never reuses the IDs from the
source store, and it never tries to match records by name. There is no
last-writer-wins, no name-match merge, no in-place update — import is a clean
**create** of every record into the target store, with all parent/child and
dependency references rewritten to the new IDs.

This is "migrate-first" semantics: an import produces a fresh, self-consistent
copy of the graph in the target store. (The earlier name-match / last-writer-wins
behavior of the retired dev-test `sync` mechanism is gone.)

Practical consequence: **importing the same file twice creates two copies.**
Import into an empty or new store, not on top of an existing graph you want to
preserve.

## Moving work to another store

```bash
# 1. With the SOURCE store active, export your whole store FIRST.
weft export --output move.interchange.json

# 2. Make the TARGET store active: run from another checkout, or install or
#    remove a storage provider so source precedence selects a different one.

# 3. Import the file into the target store.
weft import --file move.interchange.json
```

**Export before you switch.** `export` always reads whichever store is currently
active, so once a different provider owns storage, the old store is no longer the
one it reads. Your old data is not gone (with weft-local, the SQLite file is
untouched), but exporting after the switch would export the new, possibly empty,
store instead of your work. For the same reason the `--db` flag, which selects
weft-local's SQLite path, is refused while a provider that does not consume a local
store owns storage ([explicit-store-selection.md](architecture/explicit-store-selection.md)).

### What survives a move

Every record in the file is either created in the target store or named in the
import result's **`unsupported`** set: a store that cannot persist a record kind
reports it rather than dropping it silently, so `imported + unsupported` accounts
for everything exported. Read the `unsupported` set after an import; those records
are still in the file and in the source store.

weft-local's import reports escalations as unsupported only when it has neither a
project root nor an explicit store to write them to
(`plugins/weft-local/handlers_interchange_import.go`). Another storage provider may
lack a write surface for other kinds; its import result names them the same way.

Creating a task with a project and no journey auto-attaches a default *Backlog*
journey, and upgrading an existing store runs a one-time migration that backfills
pre-existing journey-less tasks onto their project's default journey. So exported
tasks normally carry a journey; only a task with no project at all can be
journey-less, which a store that requires a journey reports as `unsupported`.

Representations may differ between stores (for example, project priority is
categorical in weft-local); an import maps between them and preserves ordering.
That is a representation difference, not data loss.

## Resolving a legacy project store

The weft-local plugin uses `.weft/sdlc.db` for project data. A populated
`.weft/weft.db` beside it requires an explicit choice about which store to keep
active.

1. Stop every daemon, worker, MCP session, older Weft binary and SQLite client
   that can open the project stores. Keep them stopped through preview and apply.
   Run `weft quest-migrate --project-store --dry-run` from the project. It compares
   both stores on private copies, including committed WAL rows, and shows record
   counts, creation and update timestamps, and each family member's modification
   time. A WAL can contain newer work even when the main file looks older.
   Inspect the actual records on separate copies if the evidence conflicts.
2. If `sdlc.db` holds the work you want to keep active, use the preview
   confirmation ID:

   ```bash
   weft quest-migrate --project-store --archive-legacy --confirm-preview <id>
   ```

   The dry run still reports `destination_occupied` (exit 2) because cutover
   would require a vacant destination. When both stores can be inspected and
   the canonical store is populated, the same result includes the archive
   confirmation ID. Apply compares both families again and refuses a stale ID.
   Get a fresh preview and review the evidence if any member changed.
   Archive leaves `sdlc.db`, its companions and `quest.db` byte-for-byte intact.
   It retains the legacy main file and its companions in the reported archive,
   with a separate verified recovery copy. Use `--json` for a single structured
   result with evidence and recovery paths.
3. If `weft.db` holds the authoritative data, cutover requires all canonical
   names to be vacant. If the other store contains work worth retaining,
   preserve and verify that family separately before making the destination
   vacant. Run `weft quest-migrate --project-store` after verifying the choice.
   The command backs up the legacy store, imports legacy quests when present,
   publishes a WAL-inclusive copy as `sdlc.db` and archives the legacy family.
   It accepts an empty quest destination or an exact prior import. The next
   normal weft-local open performs any required schema upgrade.
4. Verify the resulting project records and keep the reported recovery files.
   For cutover, also verify any imported quests and retain the backup and orphan
   report. A completed retry reports `no_legacy_store`.

### Recovering an interrupted legacy-only archive

If migration reports a pending record, keep the reported archive and recovery
directories. Weft blocks normal opens and further migrations while
`.weft/.legacy-archive-pending.json` exists, even when `weft.db` has already
moved. The record lists the archive and recovery paths and the expected sizes
and SHA-256 digests of the family members.

Keep all clients stopped throughout recovery. Check each member against the
pending record and verify a separate copy of the complete recovery family with a
WAL-aware SQLite reader and `PRAGMA integrity_check`. Either finish moving
remaining original members to the retirement directory or restore the complete
legacy family from the recovery copy under its original names. In either case,
verify any existing destination member before using it and preserve differing
files separately. Avoid overwriting any existing member. Keep the recovery copy
intact and leave the canonical family at its original paths. After verifying the
recovered layout, sync its files and directories, then remove the pending record
and sync `.weft` again before restarting clients. Restoring the legacy family
restores the startup choice and allows a fresh preview.

### Recovering from incomplete publication or archival

If the command reports `publish_durability_uncertain`, the link to
`sdlc.db` was created but its directory sync failed. The original legacy
filename was left in place. Keep both names and the reported backup. Stop all
project clients before inspecting or moving either store.

1. Confirm which files exist after the storage problem is resolved. Use a
   read-only SQLite connection and `PRAGMA integrity_check` on the backup.
   Inspect the installed file separately if it exists. Check that the expected
   project data and any imported quests are present. Use a compatible SQLite
   reader before opening either database through the writable weft-local opener.
2. If the installed copy is present and verified, retain it. Complete legacy
   archival offline by moving the old main file and any remaining matching
   companions into a recovery directory. For `legacy_archive_incomplete` after cutover, the
   reported archive directory may already contain the old main. Gather its
   remaining companions there without overwriting any existing files. Keep the
   backup intact.
3. If the installed file is missing or cannot be verified, preserve any partial
   copy with its own companions. Restore the legacy family from the verified
   backup or the previously retained intact original, following the restore
   steps below. Then retry with the canonical name and all its companions free.
   An already copied quest store must still exactly match for a retry to reuse it.

A staging-cleanup error names the remaining `.legacy-install-*` path. Keep
it with the other recovery files until you verify the backup and whichever
store is installed. Complete cleanup offline before retrying.

## Upgrading a weft-local SQLite store

When a supported schema upgrade can drop or rebuild a table, weft-local
automatically writes one consistent SQLite backup beside the selected store.
The suffix is `.pre-migration-v<source-version>-<UTC timestamp>-<random>.backup`.
Weft reports the full path before the upgrade. The backup includes committed
WAL data and is readable only by the file owner.

Before upgrading, allow free space at least equal to the **database file plus
its WAL** on the store filesystem, with additional headroom for the migration's
own journal or WAL growth. For a large store, stop writers and allow time for
the copy. If the backup fails, weft refuses the upgrade before changing the
source schema. For a disk space error, free space beside the store and retry.
Keep any backups you need for rollback.

To restore a backup:

1. Stop every weft daemon, worker, and MCP session that can open the selected
   store. Keep the backup itself intact.
2. Open the backup read-only in SQLite and run `PRAGMA integrity_check`.
   Check the source version with
   `SELECT value FROM _weft_meta WHERE key='schema_version';`.
3. Move the live database and any matching `-wal`, `-shm`, and `-journal`
   files into a separate recovery directory together. Copy the backup to the
   selected database path with owner-only permissions. Leave the old companion
   files with the moved database.
4. Read the restored database with a compatible weft version, or extract the
   needed data before opening it with the upgraded version. The upgraded opener
   can reapply the migration. If extracting legacy quest rows, run
   `weft quest-migrate --source <path-to-backup-copy>` with the project
   quiesced and an empty quest destination.

Restoring replaces the selected store's state with the snapshot, including
rolling back any changes made after it. The separate quest and daemon stores
have their own recovery procedures.

## Verifying a round-trip

[`plugins/weft-local/interchange_migrate_escape_e2e_test.go`](../plugins/weft-local/interchange_migrate_escape_e2e_test.go)
runs the real `weft export` over a full local graph, including record kinds that
another store might not accept (proving they reach the boundary), and the real
`weft import` over an envelope shaped like another store's export (proving fresh
local IDs and remapped references). Both sides of any move meet at the frozen
[`syncinterchange.Envelope`](../pkg/syncinterchange/format.go) JSON file.

To check a move yourself, compare `export`'s `counts` with `import`'s `imported`
plus its `unsupported` set.

## FAQ

**Will import overwrite my existing data?** No. Import always *creates* with
fresh IDs. Import into an empty/new store.

**Can I move just part of my graph?** `weft export` dumps the whole active
store. To move a subset, export the whole thing and edit the JSON file before
importing — it is plain, documented JSON
([format spec](architecture/interchange-format.md)).

**Is the file format stable?** Yes — it is the versioned
`weft.interchange/v1` format. Additive changes (new fields, new entity slices)
do not break older readers and do not bump the version; only a breaking change
bumps it. See the [format spec](architecture/interchange-format.md#version).

**What if a reference points at a record that isn't in the file?** Import rejects
it as a dangling reference rather than creating an orphan. Export only emits
records whose parents are also being exported, so a normal full-store export is
internally consistent.
