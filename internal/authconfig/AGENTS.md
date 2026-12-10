# internal/authconfig — orientation

Builds the plugin `ConfigSnapshot` the host hands to plugin subprocesses via
`WEFT_PLUGIN_CONFIG`, and resolves the auth runtime config from it.

## ⚠️ Auth precedence is TWO layers, and they resolve in opposite directions

This is the single most misread thing in the auth path. Both layers are correct;
neither alone tells you the answer.

**Host layer — `snapshot.go` `setResolvedString`:** manifest default → user
config → project config → **env var LAST, env wins**. The resolved value is
written into the `ConfigSnapshot`.

**Plugin layer — the installed auth provider's own loader** (it lives in that
provider's repository, not here; the bundled `weft-local` workflow needs no
login): if the snapshot has the key, the **snapshot wins and the env var is
ignored entirely**.

So "does `WEB_APP_URL` override the manifest?" is **yes — via the host**, which
folds env into the snapshot the plugin then obeys. It is *not* because the
plugin consults the environment; it deliberately does not. Describing this as
one layer produces confident, wrong answers.

## The keys, and which env var actually controls what

`auth.api_url` · `auth.web_app_url` · `auth.token_path` · `auth.worker_api_url`

| key | env var | controls |
|---|---|---|
| `auth.api_url` | `WEFT_API_URL` | the API the CLI/plugin calls |
| `auth.web_app_url` | **`WEB_APP_URL`** | **the host the browser is sent to for login** |

**These are different variables and setting the wrong one fails confusingly.**
Setting only `WEFT_API_URL` leaves the browser pointed at the manifest default —
which is how a login flow was shipped pointing at a hostname that did not
resolve at all, while every API-side check passed.

Manifest defaults come from the active plugin's `auth` component config
(`pluginAuthConfigString`), taken in source-precedence order — so the manifest
of the installed plugin that serves `auth` supplies these, not core. Core has no
web-app default, and the bundled weft-local plugin needs no login.
**Only enabled plugins contribute:** `Load` discovers with `plugin.DiscoverEnabled`,
so a plugin in `plugins_disabled` supplies no auth defaults, and `weft auth login`
names the disabled plugin to enable. Credentials configure the selected provider;
they never select a daemon owner
([daemon-owner-bindings.md](../../docs/architecture/daemon-owner-bindings.md)).

## Non-auth snapshot values come from the per-key resolved config

The other values `BuildPluginConfigSnapshot` writes come from `internal/config`'s
per-key tier merge, not from this package's four-way auth merge. A plugin-declared
key is forwarded only when an operator set it in some tier; an unset key is omitted
so the plugin applies its own default. See
[config-resolution.md](../../docs/architecture/config-resolution.md).

## Testing auth flows: a scrubbed HOME cannot complete a login

Session persistence belongs to the plugin that serves login, and a
keychain-backed store (the host's own worker credentials use one:
`internal/worker/credential_source_keychain.go`) cannot work under a redirected
`HOME`. On macOS a redirected `HOME` has no login keychain, so the Security
framework raises a "Keychain Not Found" dialog and the flow cannot complete.
**Never answer that dialog with "Reset To Defaults."**

Clean-room verification in a scrubbed HOME is the right technique for *asset*
and *store* behaviour, and structurally cannot work for keychain-backed auth.

## See also

- [`internal/config/AGENTS.md`](../config/AGENTS.md) — per-key tier resolution
- [`docs/plugins/environment-and-transport.md`](../../docs/plugins/environment-and-transport.md) — the `WEFT_PLUGIN_CONFIG` environment contract

## Task credential selection precedes profile configuration

A present `WEFT_TASK_TOKEN` selects executor authentication in consuming stdio
providers before profile/keychain/session initialization, with no fallback or
profile writes. The host only forwards configuration and declaration-gated
credentials; it does not load a profile. Diagnostics skip profile probes and
repair suggestions when this source is present. Route host auth file operations
through the read/stat/access seam; `ObserveFileAccess` observes attempts without
contents. Keep the source boundary and host profile-consumer inventory tests
current. See [execution credentials](../../docs/architecture/execution-credentials.md).
