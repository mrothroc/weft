# docs — contributor guidance and runtime contracts

Keep this file an index; put details in the focused document for the owning surface.

- For predictable mistakes and safeguards, read [mistake-proofing](architecture/mistake-proofing.md).
  Distinguish prevention, detection and advice; describe actual coverage.
- Read [maintainer-guide.md](maintainer-guide.md) for verification and delivery.
  Generated regions are edited at their producer, never in their rendered copy.
- User-served SDLC topics belong in [sdlc-contract/docs](../sdlc-contract/docs/),
  not here; its [README](../sdlc-contract/README.md) explains staging and consumers.
- Check the relevant [ADR](adr/) status and the implementation before changing a
  runtime claim. Proposed records are not ratified policy. Preserve historical
  decisions; correct current guidance without rewriting their history.
- Run the prose lints before pushing any `.md` change, and check commit bodies by hand,
  since no lint reads them: [maintainer-guide § Verification traps](maintainer-guide.md#verification-traps).
- Keep tracker IDs and transient backlog status out of enduring guidance. Use
  concrete examples and links to contracts; maintainer-private notes stay local.
- No internal 17-or-more-digit work-item ID in any tracked text file, `.md` and
  ADRs included; cite the evidence in prose. `lint-comment-id-leak` enforces it,
  and the only escape is a reasoned exact (path, value) entry in
  `tools/lint-comment-id-leak/id_exemptions.go` — never a directory exemption.
