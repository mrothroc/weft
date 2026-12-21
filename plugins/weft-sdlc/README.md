# weft-sdlc

Run `weft install --client claude-code` from the checkout to sync skills,
commands and the background Stop hook. It requires Python 3.8 or later with
`fcntl`. Install records the absolute Python and weft paths and checks the
workspace and pending count. Reinstall after moving either executable.

User scope uses `~/.claude/settings.json`. Project scope writes
`.claude/settings.local.json` unless the managed group already lives in
`.claude/settings.json`. Uninstall removes only the unchanged managed group
and script. Preserve the managed index for updates and removal.

Set `name` and `project_id`, skip completed steps and repeat assignment for
each project. Keep the same store and install scope throughout.

```sh
weft workspace create "$name"
weft workspace assign "$name" "$project_id"
weft workspace bind "$name"
weft install --client claude-code
```

One user install follows the checkout's binding. Linked worktrees share the
binding. Select a shared local store with `--install-db` when needed.
The provider must support pending request summaries for the bound workspace.
The hook shows new questions once per session, retaining workspace totals.
Only runs count as blocking. The operator answers. Failure, timeout or a
continuation stays silent. Run install again to check the configuration.

To check a new client version manually, leave one question pending and
finish a turn with the input open. Send no further message. Confirm a
single background wake, then a Stop with `stop_hook_active=true` and no
further turn. This sequence was observed on Claude Code 2.1.351.
