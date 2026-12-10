# core/execproc — agent orientation

The domain-neutral subprocess primitive: spawning, bounded capture, timeout and
cancel classification, process-group kill, and observed launches with process-tree
evidence. Full doc: [execproc-cli-primitive.md](../../docs/architecture/execproc-cli-primitive.md).

- **Capture completion is EOF evidence, never drain:** [field and shared lifecycle-free helper](../../docs/architecture/execproc-cli-primitive.md#capture-completion).

- **Standard-library dependencies only, and no domain vocabulary.** The shared
  `core/internal/boundedtext` helper follows the same dependency rule. Credentials such as
  `WEFT_TASK_TOKEN` stay in `internal/`; this package only applies generic environment
  overlays.
- **A successful `StartObserved` must be followed by `WaitObserved`.** Its post-join
  census proves drain. A post-start error already owns cleanup/join and returns a
  typed `ProcessObservationError` with copied local evidence: never wait or retry
  that uncertain launch again. `Result.Class=StartError` alone proves no absence
  of effects.
- **Never claim a drain you cannot prove.** `DrainKnown` requires a successful
  post-join census covering every retained identity as gone or zombie, with no
  other anomaly or live original-group obstruction. Only explicitly classified
  whole-table list EIO/EINTR/EAGAIN outages can recover through that proof;
  reason records recovery and their total count. Every other evidence failure
  stays sticky, including identity conflicts and unreadable rows. Observation-stop
  cancellation keeps its non-latching behavior. `Owned` is the residual roster
  plus captured leader anchor, **not a lifetime genealogy**. Only an accepted
  complete census proving a descendant PID absent retires it. Present mismatches
  remain fail-closed; neither retirement nor a short roster clears uncertainty.
- **A group EPERM is a refusal, never lifecycle proof.** Only a fresh complete census with no live obstruction or identity uncertainty can discharge it: uncertain-launch cleanup's first census, or the termination controller's quiescence proof taken after the refused TERM or KILL (Darwin refuses every signal to a zombie-only group). A live member or failed census keeps the refusal hard even after later absence. This never grants an uncertain launch `DrainKnown`.
- **Proving a started child ignores cancellation, within a bound.** After a
  successful `cmd.Start`, Capture and Started each run on a cancellation-independent
  context bounded by `launchProofBudget` (so a cancelled run may return up to about
  10 s late); BeforeStart stays on the run's context and the command is bound to it,
  so an already cancelled run starts no child:
  [§ Observed launches](../../docs/architecture/execproc-cli-primitive.md#observed-launches-and-the-process-census).
- **Cleanup census waits are bounded.** Evidence delivery receives a fixed budget;
  Capture and observer callbacks must honor context. The direct child wait still
  depends on process termination. A census probe ignoring context cannot hang its
  caller.
- **Failed post-join traces are optional evidence, not proof authority.** They
  retain the last failed sample with the initial trace shape and unchanged
  version 2 probe schema. Both phase suffixes share the 512-byte reason
  budget, with classification/counts first. Freeze/copy before observer callbacks.
- **Process identity and the census come from a `ProcessIdentityProbe`**; the host's
  probe is `internal/procidentity`.
- **Native periodic sampling is shared by all observed commands in the process.**
  One full-table read feeds per-scope evidence at the fastest active cadence:
  5 ms for the first second after launch and one second after any owned PID/birth
  addition or complete-absence retirement; failures also restart that fast window.
  Stable trees use 100 ms. Initial and post-join proof use fresh direct censuses;
  cleanup budgets, 5 ms retries and complete-census-only drain stay unchanged.
- **The wider stable-tree discovery window is accepted, not containment.** An unseen
  detached or reparented child can escape between samples (nominally up to 100 ms
  while stable), and captured identities remain obligations until complete absence
  proof. Subscriber frame rules, slow-subscriber behaviour and fencing:
  [§ Adaptive shared observation](../../docs/architecture/execproc-cli-primitive.md#adaptive-shared-observation)
  and [§ Accepted detection window](../../docs/architecture/execproc-cli-primitive.md#accepted-detection-window).
- **Every engine path terminates through the one termination controller:** group
  SIGTERM, a bounded grace, then group SIGKILL. Registration guards refuse an adapter
  that opts out. Prove the ordering in this package's termination tests; an
  end-to-end run cannot, because the wait-delay backstop and descendant cleanup also
  remove the engine: [§ Engine termination](../../docs/architecture/execproc-cli-primitive.md#engine-termination-and-census-proof).
- **Original-group adoption ends at join; traced identities survive group changes.** Optional identity signalling never kills a new group.
- **A detached and reparented escapee missed before observation, including during a recovered census gap, is not detected; the run can report a scoped drain.** This accepted limit is not containment. See the full doc.
