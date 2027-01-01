# Ad hoc Git destinations

Use a dedicated clone for each ad hoc lease. At commit `7eed28e9`,
`core/executor/external_effect.go:239` passes the workspace root to
`newEffectSnapshot`. In `core/executor/workspace_external_effect.go:229`
that root goes to `effectDestinationsWithLocators` (lines 111–155).
It lists remotes and resolves all fetch and push URLs there. It does
not enumerate the source checkout's remotes separately.

## Why a separate clone

I compared a linked checkout with `extensions.worktreeConfig=true` to
a worktree of a dedicated bare clone. The source had a local seed commit
and origin `<probe>/shared.git`. The dedicated clone came from a bare
copy of the seed at `<probe>/private.git`. With system, global and injected
Git configuration excluded, I ran these commands in the probe directory.

```sh
git -C source worktree add -q --detach ../linked
git -C linked config --worktree remote.origin.url "$PWD/private.git"
git clone -q --bare --no-local "$PWD/private.git" execution.git
git -C execution.git worktree add -q --detach ../tree
for d in linked tree; do
  echo "$d"
  git -C "$d" remote
  git -C "$d" remote get-url --all origin
  git -C "$d" remote get-url --all --push origin
done
```

Observed output with the temporary directory abbreviated to `<probe>`

```text
linked
origin
<probe>/shared.git
<probe>/private.git
<probe>/shared.git
<probe>/private.git
tree
origin
<probe>/private.git
<probe>/private.git
```

Git combined the linked checkout's URL with the common configuration.
The dedicated clone exposed only the private store in both directions.

## Delivery and retention

The host transfers the pinned commit graph into the private store and
clones it into the lease slot. The observer requires a single origin
whose fetch and push URLs both resolve to that store. This isolates
configured destinations under cooperative execution. It provides no
network confinement.

After an unchanged observation the host copies the inspected commit
back under the active grant and compares the previous tip before moving
the local source lease branch. A failed process census can leave a
committed partial result. Preserving that commit neither proves drain
nor authorizes cleanup. The workspace record binds both repositories
to the slot for settlement or later authorized prune.
