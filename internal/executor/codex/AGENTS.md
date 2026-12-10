# Codex executor

Route every fresh and resumed turn through `buildCodexArgs` and the bounded
binary version check. `TestCodexArgvOwner` guards the argv builder across the
Go workspace. Use fake executables in automated engine tests.

See the [Codex sandbox and approval contract](../../../docs/architecture/stage-execution-settings.md#codex-sandbox-and-approval)
for policy, version admission and managed writable roots.
