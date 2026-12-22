# weft-sdlc

Run `weft install --client claude-code` from the checkout to sync skills,
commands and the managed Stop group. It requires Python 3.8 or later with
`fcntl`. Install records the absolute Python and weft paths and checks the
workspace and pending count. Reinstall after moving either executable.

User scope uses `~/.claude/settings.json`. Project scope writes
`.claude/settings.local.json` unless the managed group already lives in
`.claude/settings.json`. Uninstall removes only the unchanged managed group
and unchanged scripts. Preserve the managed index for updates and removal.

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
The reminder shows new questions once per session, retaining workspace totals.
Only runs count as blocking. The operator answers. Failure, timeout or a
continuation stays silent. Run install again to check the configuration.

To check a new client version manually, leave one question pending and
finish a turn with the input open. Send no further message. Confirm a
single background wake, then a Stop with `stop_hook_active=true` and no
further turn. This sequence was observed on Claude Code 2.1.351.

## Asking the operator

Search knowledge first. From Claude Code’s Bash tool, use the Python 3
helper to file a question from the current directory and store. Each
`check` or `record` uses the original directory and store for each request,
even after you switch worktrees. If a worktree is gone, use `--keep` for
that ID and continue with the others. The operator can still answer it.

With Python 3.8+ and `fcntl` available, `weft install --client claude-code`
places `weft-ask.py` in `~/.claude/hooks` for user scope or the project’s
`.claude/hooks` for project scope. The example uses user scope.
For a source checkout use `plugins/weft-sdlc/hooks/weft-ask.py` directly.

```sh
helper="$HOME/.claude/hooks/weft-ask.py"
python3 -I "$helper" ask "$pid" "Ship today? I recommend waiting." "Wait" "Ship"
python3 -I "$helper" check "$pid"
```

Save the ID. Filing returns within ten seconds. If submission is uncertain,
inspect `weft decisions list --view requests --state all --project-id "$pid" --output-format json`
before retrying. Continue independent work and explicitly check when you
return. Pending and cancelled requests grant no approval. For an answer,
read back `answer.knowledge_decision_id` and cite that ID.

If the operator replies elsewhere, list your outstanding questions and
account for each ID. For example, with one reply and one unrelated request,

```sh
python3 -I "$helper" record "$pid"
python3 -I "$helper" record "$pid" --settle "$answered" "Wait until Monday" --keep "$other"
```

Use only the operator’s words. A literal option key selects that option.
Other replies use the stored `record` option and preserve the exact note.
The answer creates linked knowledge. Never write a second decision.
For an unrelated human decision, keep all pending IDs explicitly and add
`--title` and `--rationale`. Direct `weft knowledge decide` bypasses this check.

The helper uses `weft` on PATH and private files under `~/.weft/ask` keyed
by `CLAUDE_CODE_SESSION_ID` and project. Resuming the same session preserves
tracking. A new session can inspect the provider’s request list but inherits
no tracked IDs.

### Stop watcher

Install registers two background commands in one Stop group. The reminder
runs first in the settings list, followed by the resolved Python running
`-I <installed-weft-ask.py> check --stop` with `asyncRewake` enabled.
The watcher checks this session’s requests
at the end of every turn, including the first turn after resume. A second
Stop asks the existing watcher to check immediately. No open requests means
no provider calls. The watcher reads each ID directly every five minutes
for up to 24 hours from its first Stop. The bundled summary covers only one
project. Each request uses its original directory, store and provider.

An answer, cancellation or first expiry wakes the session once. Expiry
keeps the request pending. Later Stops still check it once per turn.
If the client cuts the watcher short, the next Stop uses the remaining
window. A failed lookup leaves requests tracked for the next check.
For questions filed before this watcher upgrade, run `check <pid>` once
per project to import the old project-specific files.

Claude Code enforces hook timeouts. We use 43200 seconds because Claude
Code 2.1.351 accepted that value and woke after 690 seconds. Longer waits,
interactive terminals and machine sleep still need live validation.
Each run reserves a 300-second margin. An idle session with unanswered
questions gets one short wake about every 12 hours until 24 hours pass.
No action is needed. The next Stop starts another run without extending
any request’s deadline.

Tests set `WEFT_ASK_TEST=1` to shorten `WEFT_ASK_TEST_INTERVAL`,
`WEFT_ASK_TEST_WINDOW` and `WEFT_ASK_TEST_RUN_LIMIT` (seconds) so they
can exercise polling, restart and expiry without waiting a day.

#### Live check after installation

Record client, weft and provider versions, settings, request IDs, watcher
PIDs, exit codes and UTC timestamps. In an idle interactive session, wait
longer than 690 seconds before answering from another terminal. Confirm
one receipt and continuation without typing. Repeat for cancellation.
Leave a question open through 24 hours. Verify each run exits itself
before 43200 seconds, its waiting notice wakes the session and the next
Stop starts a new PID. Confirm one expiry notice and delivery of a late
answer on the next turn. Record any sleep or early cutoff. End a session
normally during a wait and confirm no watcher process remains.
