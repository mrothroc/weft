# Release ordering

Release dependencies are now the only thing that orders releases. `train:` and
`phase:` labels group and number releases; they no longer block anything. A task
in a phase-3 release can be claimed and worked while phase 1 is open, and a
phase-3 release can deploy before phase 1 unless a dependency says otherwise.

Where one release must ship before another, declare it:

```
weft releases add_dep --release-id <later> --depends-on-release-id <earlier>
```

The `release_shipped` deploy gate now enforces it. A release cannot deploy while
a release it depends on is neither deployed nor archived; the refusal is a
`release_dependencies` violation naming each unshipped release. A dependency
orders deploys only: it never blocks claiming or working on the dependent
release. Releases whose dependencies were never enforced before may now be
refused at deploy; deploy the named release first, or remove a dependency that
no longer applies with `weft releases remove_dep`.

Archiving a release counts as shipped for its dependents, even if it never
deployed, and the deploy result records it as an informational
`release_dependencies_archived_blocker`. Cancel a release instead if it should
keep blocking.

A project `.weft/process.yaml` that still binds a precondition check this
release removed is not refused at load: `weft workflow show` validates gate
bindings, not precondition names. It is refused when a path that evaluates
definition bindings reaches that edge (the status-update path, the ad hoc
state edge, and the scheduler's transition endpoint), with
`precondition "..." is not registered`; the plain claim lane evaluates no
definition bindings. Fix it by deleting the stale binding, or regenerate the
project workflow from the served definition:

```
mv .weft/process.yaml .weft/process.yaml.bak
weft workflow show --project > .weft/process.yaml.draft
mv .weft/process.yaml.draft .weft/process.yaml
```

and re-apply any customizations from the backup.
