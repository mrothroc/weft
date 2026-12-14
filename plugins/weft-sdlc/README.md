# weft-sdlc

Weft syncs SDLC skills and slash commands through `weft install`. To load the
native Claude Code hooks as well, launch Claude from the project directory
with the plugin directory on disk. For example, in a multi-project workspace,
select one project for this session with the hook's `WEFT_PROJECT_ID` setting.

```sh
WEFT_PROJECT_ID=demo claude --plugin-dir /absolute/path/to/plugins/weft-sdlc
```

Omit the variable when the checkout's bound Weft workspace has one project.
The hook uses `weft decisions list --view requests --state pending --summary`
and adds `--project-id` when specified. It never requests all projects.
The hook uses POSIX sh and the standard sleep utility. Keep `weft` on PATH.
The `--summary` option belongs to `weft-local`. It returns plain text for one
project. Omit it for structured JSON or MCP results.

On `SessionStart` and `UserPromptSubmit`, Claude receives the pending count
and a preview of request IDs, subjects and questions. A `+` after the count
means more pages exist. Question previews use up to 768 UTF-8 bytes. Only
whole lines that fit within 2,048 bytes are shown. A final `...` marks omitted rows.
An empty list is silent.
Missing tools, ambiguous scope, provider failures and the three-second
deadline produce one notice and exit successfully. Claude's hook timeout is
four seconds. The hook only reads requests. Leave answers to the operator.
