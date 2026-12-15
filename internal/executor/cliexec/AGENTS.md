# internal/executor/cliexec — agent orientation

Shared CLI-engine execution: argv/spec construction, the quest prompt builder and the
revision-feedback encoder used by every CLI engine path (in-process adapters, native
sessions, worker adapters, stdio and scheduler hydration).

- **All revision feedback is rendered by `RenderFeedbackData`.** Gate and artifact-hook
  findings (with severity) and human resume decisions go into one delimited, escaped
  data block. A new engine or prompt template calls it; it never formats `revision` or
  `resume_decisions` itself. Before this encoder, the lease carried the revision and no
  prompt rendered it, so engines retried blind.
- **Feedback is data, not instructions.** Finding text can contain anything, including
  the closing delimiter or text addressed to the model;
  `TestPromptFeedbackCannotBreakDataFraming` pins that it stays inside the block. Keep
  it passing when changing the format.
- **The process-hygiene rule is owned here.** `EngineProcessRule` and
  `PrependEngineProcessRule` live in `questprompt.go`; `runcomposition` prepends it
  (idempotently) for every managed run, pool and ad hoc alike. It keeps engines from
  starting detached load generators, using `pkill`/`killall`, leaking processes, or
  writing scratch files to `/tmp`.
- **A successful process always ends in a `complete` event here.** Engine-requested
  escalation is produced only by the foreground `claude` stream parser, so the
  worker-surface adapters cannot escalate on the engine's request:
  [executor-adapters.md § Built-in Adapters](../../mcp/docs/executor-adapters.md#built-in-adapters).
- **Prompt goldens change deliberately.** Update the golden in the same commit as the
  rendering change and say why; other adapters' goldens stay byte-identical.

More: [stage-execution-settings.md § Revision feedback](../../../docs/architecture/stage-execution-settings.md#revision-feedback).
