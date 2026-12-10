# gates/code — weft-local's deterministic code review

`StaticGate` is the evaluator behind weft-local's `code.review`: file integrity, selected
secret and marker patterns, Go syntax, companion-test presence and function length. It
never compiles, runs tests or calls a model.

Full docs:
- [verification-pipeline.md](../../../../docs/architecture/verification-pipeline.md) —
  what each check covers, scoring and the release-scoped completeness rules.
- [code-review-invocation.md](../../../../docs/architecture/code-review-invocation.md) —
  the call shape, unscoped versus release-scoped reviews, batching.
- [releasecode/AGENTS.md](../../internal/releasecode/AGENTS.md) — the evidence a scoped
  review records.

## What bites

- **Two entry points, two contracts.** `Check` serves the unscoped diagnostic review.
  `EvaluateComplete` serves the release-scoped review and must tell "zero findings" apart
  from "did not finish": a parse error, scanner error, cancellation or empty roster is an
  error, never an empty result. The per-file check counts recorded as evidence are
  computed in `EvaluateComplete`; when you add a check, update that accounting so the
  evidence still describes what ran.
- **`ScopedDisposition` vetoes on any HIGH or CRITICAL finding** before the weighted
  score is consulted. Lowering a finding's severity changes what can deploy; treat it as
  a policy change.
- **The evidence records an evaluator and policy version set by the scoped handler**
  (`handlers_code_release.go`); nothing changes them automatically when the checks here
  change. **PolicyVersion `"2"`** keeps the independent AKIA format check and makes
  password, api_key and secret/token findings value-based: literals require printable
  ASCII bytes, Shannon entropy >= 3.0 bits/byte (log base 2), and two character classes
  (lowercase, uppercase, digits, non-name punctuation). Generic secret/token and
  api_key literals require at least 12 bytes; password/passwd/pwd literals require at
  least 8. Name separators `-_./:` and whitespace do not create a punctuation class.
  Key components split on `_`/`-` and on lower-to-upper case boundaries, so camelCase
  credential names (authToken, dbPassword) are recognized while whole-component
  matching keeps "tokenized" out. Key-only literals are INFO; runtime references and
  flag-name fragments are not credential material. Bare `$NAME` is a runtime reference
  only when the whole word matches `[A-Z_][A-Z0-9_]*`; every other word after `$`
  (lowercase, mixed-case, or digit-led) is judged as literal text. A reference cannot
  hide a qualifying literal: the spans either side are judged separately and joined
  with the references removed. Saved text uses the same rules. These are
  heuristics, not a complete secret scanner. Otherwise complete approved rows recorded
  under **PolicyVersion `"1"` remain valid evidence**; no forced re-review or history
  rewrite accompanies the bump. Latest-wins is unchanged: a newer incomplete or
  nonapproved attempt still supersedes an older approval.
- **Companion-test presence is not test evidence.** Do not describe a passing review as
  proof that tests ran or cover the change.
