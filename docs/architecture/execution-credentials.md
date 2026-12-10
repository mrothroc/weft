# Scoped execution credentials

A supervisor can run a guarded executor using a credential issued for that
execution. Core requests and carries opaque credentials; the selected storage
plugin issues them and enforces scope, subject and expiry. This follows
[capability ownership boundaries](../plugin-equivalence.md#capability-ownership-boundaries).
It preserves the executor-first claim rule in
[ADR 0001 Amendment 4](../adr/0001-design-primer-authorship-continuity.md): supplying
credentials neither claims work nor waives authorship or independent review.

## Request and launch

```sh
weft auth exec --scope-id <reference> --subject-id <executor> --ttl 1h -- <program> [args...]
```

The program can be a guarded launcher. Its existing guards remain in effect.
When stdin is a terminal, the foreground wrapper copies input through an owned
pipe: **the child sees a pipe, not a TTY**. Redirected stdin (including pipes,
files and `/dev/null`) passes through unchanged. The child retains its separate
process group for cancellation. On child exit or cancellation, the wrapper closes
its owned input descriptors and joins the copy goroutine. It does not close the
caller's stdin, change its blocking flags or alter terminal modes. If the terminal cannot be independently
reopened for cancellable reads, the command refuses before launching the child.

There is no print-token or credential-file mode. The command captures the active
storage binding, validates it and pins the request to that owner. Resolution does
not run storage readiness, open a domain store or migrate it. Failed discovery,
failed providers and changed bindings remain failures; they are not absence.

The optional storage capability is `storage:execution-credential-v1`. Its RPC
component is `storage`, method `execution_credential_v1`. Both issuance and
credential delivery under this contract require **stdio**. No handshake feature,
MCP credential tool or daemon wire extension is involved.

The request is exactly this JSON object:

```json
{"version":1,"scope_id":"opaque-reference","subject_id":"opaque-subject","ttl_seconds":3600}
```

Version is exactly 1. Scope and subject are required, nonblank opaque strings
without control characters; they are preserved exactly, never parsed as domain
identifiers. TTL is a positive integer in seconds. The CLI defaults to one hour
and rejects fractional seconds. The provider may shorten the lifetime, apply a
maximum or refuse issuance.

The response is exactly this JSON object:

```json
{"version":1,"scope_id":"opaque-reference","subject_id":"opaque-subject","expires_at":"2030-01-01T00:00:00.000000000Z","token":"synthetic-example-token"}
```

Scope and subject must exactly echo the request. The `expires_at` wire encoding
is fixed-width UTC RFC 3339 with exactly nine fractional digits and a trailing
`Z`, emitted by `core/timefmt.Format`, including for whole-second expiries.
Providers must use this canonical encoding so downstream storage can compare
timestamps consistently.

The decoder accepts RFC 3339 UTC values ending in `Z` with whole-second or
variable fractional precision for compatibility with existing providers. It
uses `time.Parse` and compares the parsed instant to the current time, never
the timestamp text; equivalent encodings have the same expiry result. Numeric
UTC offsets (including `+00:00`) are refused. Expiry must be strictly in the
future. The provider must not issue beyond the requested TTL.
There is no empty-token success or local/no-auth response variant.

`core/plugin` owns `ExecutionCredentialRequest`, `ExecutionCredentialResponse`,
`EncodeExecutionCredentialRequest`, `DecodeExecutionCredentialRequest`,
`EncodeExecutionCredentialResponse` and `DecodeExecutionCredentialResponse`.
The host encodes requests and decodes responses; providers decode requests before
issuance effects and encode responses. Use the existing `core/plugin/transport`
framing at both ends. Codecs reject unknown fields, null required values, wrong
types, trailing JSON, incompatible versions, expired responses and echo mismatch.
Parser failures never expose raw wire bytes. The response's in-memory Token has
`json:"-"`; only its explicit wire encoder emits the secret.

An absent owner, absent declaration or missing handler returns
`CAPABILITY_UNAVAILABLE` with
`details.missing_capability = "storage:execution-credential-v1"`. Missing handler
means `METHOD_NOT_FOUND`, or `NOT_FOUND` with
`details.error_kind = "method_not_found"` (the stock dispatcher shape). Other
`NOT_FOUND`, `UNAUTHORIZED` and `FORBIDDEN` errors remain distinct. HTTP issuance
returns `FORBIDDEN`, `error_kind = "task_token_transport_unsupported"` and
`transport = "http"`. Errors follow the CLI's OODA JSON envelope on stderr plus
the root's `Error: CODE: message` line; no program starts on refusal.

## Token text and credential selection

**CONTRACT requirement:** a provider must mint task tokens matching
`[A-Za-z0-9._-]{8,8192}`. Base64url JWTs fit this alphabet.
`WEFT_TASK_TOKEN` is opaque text of **8 through 8192 ASCII bytes**, exclusively
`A-Z`, `a-z`, `0-9`, `.`, `_` and `-`. No whitespace, controls, Unicode, quotes,
backslashes, slash, padding or other punctuation is allowed. Do not trim, repair,
parse segments or infer authorization from the text. This is an interoperability
bound, not an entropy or cryptographic policy.

`ValidateTaskToken` is shared by issuance codecs and host environment admission.
Invalid inherited input, including a present empty value, fails closed before
forwarding with `INVALID_PARAMS`, `error_kind = "invalid_task_token"` and
`source = "environment"`. Invalid issuance token text uses the same typed shape
with `source = "issuance_response"`. Messages describe the format without echoing
input, fragments, length or raw responses. There is no profile fallback.

`core/plugin.CredentialEnvKeys()` returns a fresh copy of the canonical inventory:
`WEFT_API_TOKEN`, `WEFT_AUTH_TOKEN`, `WEFT_REFRESH_TOKEN`, `WEFT_API_KEY`,
`WEFT_TENANT_ID`, `WEFT_TASK_TOKEN`. Plugin attachment injects these only for
`consumes_credentials: true`; otherwise they are explicitly stripped in both
enforce and observe modes. The task key is never an ambient allowlist or neutral
key. Worker admission uses the same inventory; `WEFT_WORKER_CREDENTIAL` retains
its separate registration/trust semantics. Credentials never select an owner.

Ordinary commands (via main app boot) and one-shot
daemon routes use `plugin.AttachPluginEnvironment` to forward operator credentials
to declared consumers in both modes. The background daemon scheduler loader
(`loadDaemonSchedulerPlugins`) adds no operator credential overlay, so its
consumers can inherit ambient credentials only in observe mode and its
non-consumers receive none.

A consuming stdio provider **must select a present task token before opening or
initializing any profile, keychain or session**, or selecting other ambient
operator credentials. Use the validated value for provider authentication.
Rejection, expiry, insufficient scope and invalid input never fall back to a
broader credential. Do not refresh, write the profile or persist a session in
this mode. Ordinary nonsecret configuration reads remain permitted. When the task
key is absent, existing provider credential precedence remains unchanged.

The host resolves and forwards `auth.token_path`; it has no profile loader.
Host auth diagnostics report task-source presence and skip profile probes and
repair suggestions in this mode. `internal/authconfig.ObserveFileAccess` observes
the identified host auth read/stat/access boundary before each attempt, including
failures; it observes operation and lexical absolute path only. It is a scoped
host test seam, not a syscall monitor or evidence about a plugin's own filesystem
access. Providers prove their own profile avoidance in their repositories.

HTTP bearer `token_env` references to any canonical credential key require the
manifest's `consumes_credentials` declaration. Otherwise they are refused before
lookup with `FORBIDDEN` / `credential_environment_not_declared`. This also closes
the existing host-side HTTP substitution gap for older credential keys.
`WEFT_TASK_TOKEN` references are refused even for consumers. A present task token
causes HTTP Send and SendStream to refuse before static auth, callbacks or network
requests; task-token precedence is not implemented over HTTP.

## Delegated gate requests

A held pool acquisition may share its task bearer with an exact declaring
gate through the negotiated stdio request extension. `consumes_credentials`
continues to govern environment injection. In provider worker mode, the gate
requires the request bearer and refuses absence or rejection without opening,
refreshing or writing a user session. In ad hoc, host transition and standalone
invocations, the host sends an ordinary frame and the provider authenticates
through its own session in session mode. The host obtains no credential for
those gate calls. Delegated request literals join the existing plugin diagnostic inventory and
worker capture barrier before the frame is written. The inventory protects
late errors, progress and stderr, and cannot authorize another send.
See [delegated gate requests](../plugins/environment-and-transport.md#delegated-gate-requests).

## Secrecy, lifecycle and provider obligations

The host closes the issuance application's transports before starting the program.
It removes canonical credentials and the worker credential from the child's
inherited environment, adds exactly one task-token entry and passes argv directly.
It never mutates the parent's environment, creates a token file, prints credential
metadata or persists the token in state, checkpoints, session data or logs.
SIGINT and SIGTERM cancel issuance or the program through `core/execproc`. On
Unix, its existing process-group cleanup covers descendants that remain in the
group. Cancellation exits 1; ordinary child codes 1 through 125 are preserved.
Successful child stdout/stderr pass through without a wrapper metadata envelope.

Known inherited secret values are redacted by one host plugin-ingress policy and
one log-sink backstop using the shared literal matcher. Error details are copied
and sanitized without retaining raw unwrap causes. Codes, semantic reasons and
host cancellation/sentinel classifications are preserved; successful payloads
remain opaque. Valid task-token characters survive ordinary JSON serialization
literally, so nested JSON error bodies need no decoding or escape matcher.

Providers must never emit credentials in errors, progress, stderr or successful
content, including alternate/reversible encodings. An issuer must not disclose a
new secret before the host learns it. Executors must not print, encode or persist
their credential. Host redaction protects known literal values in conforming
protocols; it cannot contain arbitrary exfiltration by code given the credential.

The issuer authenticates the supervisor and authorizes the exact scope/subject,
issues a finite credential, and enforces scope, subject, expiry and revocation on
every provider request. Allowed domain operations and contextual reads are
provider policy. A task credential grants no worker registration, broader session
authority, further issuance, claim approval or authorship waiver. OSS does not
specify endpoints, cryptographic formats or internal token claims.

weft-local needs no remote credential and deliberately does not advertise the
issuance capability, consume credentials or mint a dummy token. `auth exec`
returns the typed capability refusal before store mutation or child launch.
Local executors run ordinary commands inside their existing guard.
