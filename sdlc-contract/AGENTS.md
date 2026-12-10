# sdlc-contract — shared workflows and served SDLC docs

- Read [README.md](README.md) before changing a workflow, doc topic or public
  contract. Edit canonical sources; regenerate or stage their consumers.
- For safeguard guidance, read [mistake-proofing](../docs/architecture/mistake-proofing.md).
  Its served summary is in [acceptance-criteria](docs/acceptance-criteria.md).
  Planning and design topics should point there rather than duplicate a manual.
- Served docs must work for installed users without a source checkout. Use the
  existing `{{invoke ...}}` form for tool calls and identify provider-specific
  behavior. A structural check is not an independent content verdict.
- After doc edits, stage the bundled package before building; commit the staged
  bodies and inventory. Out-of-tree consumers need their own dependency update.
  Topic additions also change the registry and manifests listed in the README.
