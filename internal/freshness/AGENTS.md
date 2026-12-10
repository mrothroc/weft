# internal/freshness — orientation

The single declaration of the host's **binary-freshness vocabulary**: freshness
states, reason codes, evaluation modes, and currency scopes.

## Why it exists

Two independent host producers report the same tokens:

- the MCP daemon's stale-binary guard (`internal/mcp`) — the `daemon_freshness`
  envelope attached to every MCP tool response;
- the CLI's module/plugin alignment assessment (`internal/cli/plugincheck`) —
  the `dirty_build` row reason.

Before this package each producer spelled the values as bare string literals, so
two producers could agree today and drift apart tomorrow with nothing failing.
The vocabulary is declared here once and both producers import it.

## Rules for changing it

- ⛔ **These values are on the wire.** They appear in the `daemon_freshness`
  envelope and in the CLI alignment assessment, and operators and scripts read
  them. Changing a value is a wire change, not a refactor. `vocabulary_test.go`
  pins every constant to its literal string; such an edit fails a test instead of
  shipping silently.
- **`AllReasons()` is the one enumeration** the doc generator
  (`genfreshnessregions`), the remedy-exhaustiveness test in `internal/mcp`, and
  the vocabulary guard all read. Adding a reason here makes all of them notice.
- **Host-neutral only.** This is a property of the running executable and the
  checkout it was built from. No domain vocabulary (tasks, releases, designs,
  acceptance criteria, …) may appear here.
- **`State` values are ordinary English words** (`current`, `disabled`, `stale`,
  `unverifiable`); `Reason` values are distinctive underscored tokens. A guard
  that flags bare literals by value can therefore key on reason codes only.

## Layout

| File | Holds |
|---|---|
| `states.go` | `State`, 4 constants, `AllStates()` |
| `reasons.go` | `Reason`, 12 constants, `AllReasons()` |
| `modes.go` | `Mode`, 3 constants, `AllModes()` |
| `currency.go` | `CurrencyScope`, 3 constants, `AllCurrencyScopes()` |
| `vocabulary_test.go` | wire-value lock + enumerator totality/unicity |
