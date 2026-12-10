package e2eutil

// OrchestrationWorkflow preserves the author/reviewer/author artifact and
// affinity fixture used by the orchestration capstone.
const OrchestrationWorkflow = `process:
  name: ao-capstone
  version: "1.0"
  description: "Ad hoc orchestration capstone fixture"

states:
  - name: needs_design
    executor_action: design
    execution: {engine: codex, model: ao-design-model, options: {effort: high}, session_affinity: needs_design}
    outputs:
      - {name: problem_analysis, path: .weft/artifacts/problem_analysis.md, media_type: text/markdown}
      - {name: proposed_solution, path: .weft/artifacts/proposed_solution.md, media_type: text/markdown}
      - {name: implementation_plan, path: .weft/artifacts/implementation_plan.md, media_type: text/markdown}
      - {name: technical_decisions, path: .weft/artifacts/technical_decisions.md, media_type: text/markdown}
      - {name: testing_strategy, path: .weft/artifacts/testing_strategy.md, media_type: text/markdown}
      - {name: risk_assessment, path: .weft/artifacts/risk_assessment.md, media_type: text/markdown}
    artifact_hook: {version: 1, handler: design.store_review}
    prompt_template: |
      You are in the DESIGN stage. Do NOT write implementation code yet.

      Write the six declared Markdown artifacts, each at its declared output path:
      - .weft/artifacts/problem_analysis.md
      - .weft/artifacts/proposed_solution.md
      - .weft/artifacts/implementation_plan.md
      - .weft/artifacts/technical_decisions.md
      - .weft/artifacts/testing_strategy.md
      - .weft/artifacts/risk_assessment.md

      The runner reads the completed files after you exit and stores and reviews
      them under your executing identity.
  - name: design_ready
    executor_action: design_review
    execution: {engine: pi, model: ao-review-model, independent_of: needs_design}
    outputs:
      - {name: design_verdict, path: .weft/artifacts/design-verdict.json, media_type: application/json}
    artifact_hook:
      version: 1
      handler: design.attest
      params:
        execution.requires_capability: review:design-attestation-v1
        execution.source_stage: needs_design
        execution.approved_passthrough: "true"
        revision_target: needs_design
    prompt_template: |
      Independently review the exact stored design supplied by the runner.
      Write .weft/artifacts/design-verdict.json as a JSON object with exactly
      version (1), stored_ref, revision, structural_review_id, verdict (APPROVED
      or NEEDS_REVISION), and findings (an array of objects with message and
      severity). Copy the exact reference, revision and structural receipt
      supplied as input. Do not modify the design or the implementation.
  - name: design_resume
    status_projection: ready_for_implementation
    claimable: true
    claim_target: design_claimed
  - name: design_claimed
    status_projection: claimed
  - name: ready_for_implementation
  - name: implement_design
    status_projection: in_progress
    executor_action: implement
    execution: {engine: codex, model: ao-design-model, options: {effort: medium}, session_affinity: needs_design}
    prompt_template: |
      Continue the design you produced earlier and complete the task in the
      assigned workspace. Commit your changes locally on the current branch; do
      not push.
  - name: in_progress
  - name: verified
    terminal: true
    terminal_kind: success
  - name: blocked
    terminal: true
    terminal_kind: failure

transitions:
  - from: needs_design
    to: [design_ready]
  - from: design_ready
    to: [design_resume, ready_for_implementation]
  - from: design_resume
    to: [design_claimed]
  - from: design_claimed
    to: [implement_design]
  - from: ready_for_implementation
    to: [implement_design]
  - from: implement_design
    to: [verified, blocked]
  - from: verified
    to: [in_progress]
  - from: in_progress
    to: [verified]
  - from: blocked
    to: [needs_design]

initial: needs_design

gate_bindings:
  - transition: {from: implement_design, to: verified}
    gate: verification
    auto: true
  - transition: {from: implement_design, to: verified}
    gate: acceptance_check
    auto: true

gates:
  verification: {}
  acceptance_check: {}
`

const OrchestrationDaemonConfig = `executors:
  - name: codex
    adapter: codex
    model: ao-design-model
    max_concurrent: 1
    env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, AO_WITNESS, AO_STAGE_DELAY]
  - name: pi
    adapter: pi
    model: ao-review-model
    max_concurrent: 1
    env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, AO_WITNESS, AO_STAGE_DELAY]
`
