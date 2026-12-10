# plugins/weft-sdlc — shipped skills and the tests that guard their content

The skills under `skills/` ship to every agent that installs this plugin; they are
`//go:embed`-ed, so a change needs a rebuild to be served. `skill_content_test.go` pins
phrases in a few of them.

- ⛔ **The guards cover a minority of the skills**, and they are not interchangeable.
  Enumerate the covered set with `grep -o 'skills/[a-z-]*\.md' skill_content_test.go | sort -u`;
  an unlisted skill can contradict itself and every test stays green.
- ⛔ **The test functions in `skill_content_test.go` match differently.** One collapses
  whitespace on BOTH the body and the pattern (`forbiddenPhraseAppears`); another collapses
  only the body, so a pattern containing a hard-wrap newline would be permanently dead there;
  another does no normalization, so re-wrapping a skill silently kills its assertion. Read the
  loop you are adding to before adding to it (open).
- **These are literal-phrase guards: they pin wordings, not meanings.** A paraphrase of a
  forbidden instruction passes. That reach is stated in the guard's own doc comment
  (ADR 0017). ⛔ Do not close the gap by adding synonyms: measured on the real corpus, a
  predicate armed with one witness's wording caught 0 of 8 further paraphrases and flagged the
  correct prohibition as a violation. The semantic fix is a representation change (ADR 0016).
- **Never delete or weaken an existing forbidden literal** to make a test pass; each pins a
  wording that was actually wrong. The sibling test writes them out independently of the shared
  table, so a deletion is detected rather than mirrored.
- A new required anchor must be **watched to fail** when you add it: delete the sentence, see the
  test go red naming the anchor, restore it. An anchor never broken is a guard nobody has proven.
- Read [mistake-proofing](../../docs/architecture/mistake-proofing.md) for safeguard
  guidance. Skills advise; their literal tests do not enforce agent behavior.
- Keep `pattern_guidance` within the caller's role: manual executors report readiness,
  coordinators complete after verification, and managed workers own terminal reporting.
  Generic hints may still list `complete`; the role clarification in the skill does
  not fix that runtime guidance. Do not delete the contract instruction to hide it.
  Full role guidance: [agent-supervision](../../sdlc-contract/docs/agent-supervision.md).
