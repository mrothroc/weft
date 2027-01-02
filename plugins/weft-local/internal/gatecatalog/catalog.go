// Package gatecatalog is the canonical catalog of gates exposed by the
// weft-local stdio gate component. Runtime registration and generated
// documentation both consume these names so neither surface can drift alone.
package gatecatalog

import (
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
)

const (
	PlanStructure      = "plan_structure"
	DesignCompleteness = "design_completeness"
	DocsCurrent        = "docs_current"
	Verification       = "verification"
	AcceptanceCheck    = "acceptance_check"
	StochasticEvidence = "stochastic_evidence"
	ScriptRunner       = "script_runner"
)

const (
	Deterministic = "deterministic"
	Stochastic    = "stochastic"
)

const ScriptPathRequired = "requires caller-supplied script_path; worker context supplies none"

// ScriptOutputContract is shared by generated authoring docs and runtime failures.
const ScriptOutputContract = "stdout must contain only JSON Lines findings; diagnostics go to stderr; the previous runner discarded stdout."

// Entry describes one executable gate in the public protocol catalog.
type Entry struct {
	EvaluationTimeout        time.Duration
	ValidateEvaluationPolicy bool
	WorkerContext            *process.WorkerContextSupport `json:"worker_context"`
	EvidenceHelp             string
	Name                     string
	Type                     string
	Purpose                  string
}

// Entries is ordered for stable user-facing documentation.
var Entries = []Entry{
	{Name: Verification, EvaluationTimeout: verificationbudget.Maximum, ValidateEvaluationPolicy: true, WorkerContext: &process.WorkerContextSupport{Supported: true}, Type: Deterministic, Purpose: "Run repository build/test verification.", EvidenceHelp: "Runs local build/test policy; INFO environment findings may accompany a pass. Does not verify every module in a multi-module workspace."},
	{Name: AcceptanceCheck, EvaluationTimeout: verificationbudget.Command, WorkerContext: &process.WorkerContextSupport{Supported: true}, Type: Deterministic, Purpose: "Check workspace changes, named paths and Go tests in acceptance criteria.", EvidenceHelp: "Checks for a nonempty diff and overlap with named paths. Runs local go test packages and exact TestName checks in the admitted workspace with a shared five-minute budget. This executes repository code. Unsupported commands are labeled not_applicable. With changes and no applicable checks, reports not_applicable (AC not evaluated) without pass evidence."},
	{Name: PlanStructure, WorkerContext: &process.WorkerContextSupport{Supported: false, Reason: "requires the canonical six document sections with nonempty content; worker context supplies no sections"}, Type: Deterministic, Purpose: "Check plan document structure.", EvidenceHelp: "Missing/empty sections are findings, not malformed input. Worker context supplies no plan sections."},
	{Name: DesignCompleteness, WorkerContext: &process.WorkerContextSupport{Supported: false, Reason: "requires the canonical six document sections with substantive content; worker context supplies no sections"}, Type: Deterministic, Purpose: "Check design document completeness.", EvidenceHelp: "Structural completeness only, not design approval; each required section must contain at least 10 characters. Worker context supplies no design sections."},
	{Name: DocsCurrent, WorkerContext: &process.WorkerContextSupport{Supported: true}, Type: Deterministic, Purpose: "Verify every registered generated Markdown region.", EvidenceHelp: "Accepts standard WorkflowGateInput context; {} uses the plugin project root. A supplied root must be a nonblank absolute existing directory admitted by the review-root allowlist (project root, review_roots, or linked worktree), or an exact host-attested ephemeral lease root verified through the separate live host channel. Evidence cannot mint an attestation. Attestations expire with lease authority and are invalidated by settlement, loss, abort or worker death; retained directories confer no authority. Unattested outside roots are refused; deliberately configured review_roots remain available for standalone checks. Admission permits generator execution in that workspace. Non-managed verdicts remain standalone checks. Does not establish currency of unregistered prose."},
	{Name: StochasticEvidence, WorkerContext: &process.WorkerContextSupport{Supported: false, Reason: "requires a nonblank evidence string; worker context has no defined source"}, Type: Stochastic, Purpose: "Require a non-empty evidence value.", EvidenceHelp: "Checks only for a non-empty evidence string; does not invoke an LLM or verify the evidence claim. Workflow context carries no evidence string and produces a missing_evidence finding."},
	{Name: ScriptRunner, WorkerContext: &process.WorkerContextSupport{Supported: false, Reason: ScriptPathRequired, BindingValidation: true}, Type: Deterministic, Purpose: "Execute a confined script with direct evidence or a validated workflow binding.", EvidenceHelp: "Requires WEFT_GATE_SCRIPT_ROOT and script_path, with optional args. Bound scripts receive WEFT_GATE_WORKSPACE and may also emit severity and message per line. " + ScriptOutputContract},
}

// Validate requires an explicit disposition for every bundled catalog entry.
func Validate() error {
	if len(Entries) == 0 {
		return fmt.Errorf("runtime gate catalog is empty")
	}
	seen := map[string]bool{}
	for _, entry := range Entries {
		if strings.TrimSpace(entry.Name) == "" || strings.TrimSpace(entry.Type) == "" || strings.TrimSpace(entry.Purpose) == "" || strings.TrimSpace(entry.EvidenceHelp) == "" || seen[entry.Name] {
			return fmt.Errorf("runtime gate catalog is degenerate: %q", entry.Name)
		}
		seen[entry.Name] = true
		if entry.EvaluationTimeout < 0 || entry.EvaluationTimeout > transport.MaxGateEvaluation || (entry.ValidateEvaluationPolicy && entry.EvaluationTimeout == 0) {
			return fmt.Errorf("catalog gate %q evaluation timeout %s outside supported limit %s", entry.Name, entry.EvaluationTimeout, transport.MaxGateEvaluation)
		}
		if entry.WorkerContext == nil {
			return fmt.Errorf("catalog gate %q requires explicit worker_context", entry.Name)
		}
		if err := entry.WorkerContext.Validate(); err != nil {
			return fmt.Errorf("catalog gate %q: %w", entry.Name, err)
		}
	}
	return nil
}
