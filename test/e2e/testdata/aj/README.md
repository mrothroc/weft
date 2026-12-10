# AJ release task manifest (`release_tasks.json`)

`release_tasks.json` is a **frozen snapshot** of the task list for release AJ (synthetic release id
`1000000000000001`). It is the source of truth for the AJ capstone's arm count.

## Why a snapshot and not `git log`

The capstone derives its arm set from the release's task list, never from commit messages. Two AJ
merges carry **no task id** in the commit subject, and one task landed as a two-commit pair, so
`git log --grep` yields neither a stable count nor the task ids each arm must name. The task list is
the only authority.

## Frozen, synthetic ids

The snapshot was taken on 2026-09-22 by running `weft tasks list` against the AJ release. Release AJ
is archived, so its task set no longer changes and the snapshot is not regenerated. For publication
(2026-11) every work-item id in this directory and in the AJ capstone tests was replaced by a
synthetic stand-in from one consistent mapping, so the manifest, `CONTROL.md` and the capstone's arm
registry still agree; task names and order are unchanged. Do not hand-edit ids: an id here and its
arm in `TestAJCapstone` must change together.

## How the capstone uses it

`TestAJCapstone` reads this file, drops the capstone's own id (`1000000000000002`), looks every
remaining id up in its arm registry, and fails naming **every** unregistered id. A task added to the
release later therefore cannot go silently uncovered.

The capstone does not run `weft tasks list` itself: that would make `make check` depend on a
database and a released task list, for no gain over this committed snapshot.

## AJ tasks in this snapshot (12)

| # | task id | arm? | kind |
|---|---|---|---|
| — | `1000000000000002` | capstone itself (dropped) | — |
| 01 | `1000000000000003` | arm | behaviour-changing |
| 02 | `1000000000000004` | arm | ratifying |
| 03 | `1000000000000005` | arm | behaviour-changing |
| 04 | `1000000000000006` | arm | ratifying |
| 05 | `1000000000000007` | arm | ratifying |
| 06 | `1000000000000008` | arm | behaviour-changing |
| 07 | `1000000000000009` | arm | behaviour-changing |
| 08 | `1000000000000010` | arm | behaviour-changing |
| 09 | `1000000000000011` | arm | behaviour-changing |
| 10 | `1000000000000012` | arm | behaviour-changing |
| 11 | `1000000000000013` | arm | behaviour-changing |
