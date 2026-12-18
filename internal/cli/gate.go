package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

const reviewGateEvidence = "Provider gates take evidence in project_data within the review request object. Supply the required review_kind for the selected review type." // purity-allow:provider-cloud-wire: documents the routed artifact field in CLI help
const reviewGateGuidance = reviewGateEvidence + " This result describes only the selected live provider."

const unavailableGateGuidance = "Activate a provider that declares the gate, or evaluate via a dispatched task so the binding's on_unavailable policy can apply."
const gateHelp = `Evaluate one gate without creating a work item.
Requires an initialized weft project for normal plugin startup; run weft init.
Evidence is one JSON object; use exactly one of --evidence or --evidence-file.
Host in-process gates cannot be driven by this command.
For provider gates, use --surface review. ` + reviewGateEvidence + `
Static declaration does not prove a callable handler. A pass is the selected gate's disposition, not task completion or creation of a work item.`

// gateEnvelope retains the complete provider result alongside a stable command
// disposition. A nil Passed is an error, never an inferred negative or pass.
type gateEnvelope struct {
	SchemaVersion int                      `json:"schema_version"`
	Status        string                   `json:"status"`
	Code          string                   `json:"code"`
	GateName      string                   `json:"gate_name"`
	Surface       string                   `json:"surface"`
	Provider      string                   `json:"provider"`
	Passed        *bool                    `json:"passed"`
	Violations    []result.Violation       `json:"violations"`
	Result        json.RawMessage          `json:"result"`
	Error         *transport.ProtocolError `json:"error"`
	Guidance      string                   `json:"guidance,omitempty"`
}

// gateCommandError defers failed-result rendering to the process boundary.
type gateCommandError struct {
	envelope gateEnvelope
	exit     int
}

func (e *gateCommandError) Error() string {
	if e.envelope.Error != nil {
		return e.envelope.Error.Message
	}
	return e.envelope.Code
}

func (e *gateCommandError) ExitCode() int { return e.exit }

func newGateEnvelope(name, surface string) gateEnvelope {
	return gateEnvelope{
		SchemaVersion: 1,
		GateName:      name,
		Surface:       surface,
		Violations:    []result.Violation{},
	}
}

// gateExitCodes and gateNextActions implement the approved design's exit table.
// Pass (0) and findings (2) are rendered directly from the provider result.
var gateExitCodes = map[int]string{
	3: "GATE_NOT_FOUND",
	4: "MALFORMED_EVIDENCE",
	5: "PLUGIN_UNAVAILABLE",
	6: "GATE_CANNOT_BE_DRIVEN",
	7: "GATE_ERROR",
	8: "INVALID_INVOCATION",
}

var gateNextActions = map[int]string{
	3: "Check the selected provider's available gates or select another surface.",
	4: "Supply one JSON object conforming to the provider's evidence contract.",
	5: "Check plugin configuration and availability, then retry.",
	6: "Select --surface gates or --surface review with a callable evaluate handler.",
	7: "Inspect the provider diagnostic and correct the gate configuration.",
	8: "Run weft gate run --help and correct the invocation.",
}

func gateFailure(e gateEnvelope, exit int, message string, details map[string]any) error {
	e.Status = "error"
	e.Code = gateExitCodes[exit]
	// Copy provider details before adding command guidance; callers retain ownership.
	errorDetails := make(map[string]any, len(details)+1)
	for key, value := range details {
		errorDetails[key] = value
	}
	errorDetails["next_action"] = gateNextActions[exit]
	if exit == 5 && details["reason"] == "provider_unavailable" {
		e.Guidance = unavailableGateGuidance
		errorDetails["next_action"] = unavailableGateGuidance
	}
	e.Error = &transport.ProtocolError{
		Code:    e.Code,
		Message: message,
		Details: errorDetails,
	}
	return &gateCommandError{envelope: e, exit: exit}
}

var gateCmd = &cobra.Command{
	Use:   "gate",
	Short: "Evaluate plugin gates independently",
}

// gateRunCmd owns startup so validation precedes activation and initApp errors
// receive the gate envelope. The no-op overrides the root's startup hook.
var gateRunCmd = &cobra.Command{
	Use:     "run <name>",
	Short:   "Run a gate with explicit evidence",
	Long:    gateHelp,
	Example: `  weft gate run code_review --surface review --evidence '{"project_data":{"file_content":"package example\n","file_path":"example.go"},"review_kind":"change"}'`,
	Args:    cobra.ExactArgs(1),
	PersistentPreRunE: func(*cobra.Command, []string) error {
		return nil
	},
	RunE: unboundInvocation,
}

func init() {
	gateRunCmd.Flags().String("evidence", "", "one JSON evidence object")
	gateRunCmd.Flags().String("evidence-file", "", "file containing one JSON evidence object (not JSONL)")
	gateRunCmd.Flags().String("surface", "auto", "auto, gates, or review")
	gateRunCmd.Flags().Duration("timeout", 15*time.Minute, "positive evaluation timeout after startup (omission uses the declared gate budget when available)")
	gateRunCmd.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		cmd.Long = gateHelp + "\n\n" + gateEvidenceHelp()
		gateCmd.HelpFunc()(cmd, args)
	})
	gateCmd.AddCommand(gateRunCmd)
	rootCmd.AddCommand(gateCmd)
}

// finalizeGateError exits directly to preserve the gate exit code and avoid the
// shared formatter writing a second, non-JSON error after the envelope.
func finalizeGateError(err error, remaining []string) {
	var ge *gateCommandError
	if !errors.As(err, &ge) {
		name := ""
		if len(remaining) > 0 {
			name = remaining[0]
		}
		surface, _ := gateRunCmd.Flags().GetString("surface")
		env := newGateEnvelope(name, surface)
		_ = errors.As(gateFailure(env, 8, err.Error(), nil), &ge)
	}
	if err := json.NewEncoder(os.Stdout).Encode(ge.envelope); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	exitCLIProcess(ge.exit, false)
}

func runGate(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) error {
	surface, _ := cmd.Flags().GetString("surface")
	e := newGateEnvelope(args[0], surface)
	timeout, _ := cmd.Flags().GetDuration("timeout")
	if timeout <= 0 || (surface != "auto" && surface != "gates" && surface != "review") {
		return gateFailure(e, 8, "timeout must be positive and surface must be auto, gates, or review", nil)
	}
	inline, file := cmd.Flags().Changed("evidence"), cmd.Flags().Changed("evidence-file")
	if inline == file {
		return gateFailure(e, 8, "provide exactly one of --evidence and --evidence-file", nil)
	}
	text, _ := cmd.Flags().GetString("evidence")
	raw := []byte(text)
	if file {
		path, _ := cmd.Flags().GetString("evidence-file")
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			return gateFailure(e, 4, err.Error(), nil)
		}
	}
	var object map[string]json.RawMessage
	if err := jsonstrict.Decode(raw, &object, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return gateFailure(e, 4, err.Error(), map[string]any{"error_kind": "strict_json_upgrade_required", "rule": err.(*jsonstrict.Error).Rule})
	}
	if object == nil {
		return gateFailure(e, 4, "evidence must be exactly one non-null JSON object", nil)
	}
	defer func() { _ = closeApp(cmd, args) }()
	if err := initApp(cmd, args, inputs); err != nil {
		return gateFailure(e, 5, err.Error(), map[string]any{"reason": gateStartupReason(err)})
	}
	pm := cliApp.PluginManager()
	router := plugin.NewComponentRouter(pm)
	if surface == "auto" {
		inGates, inReview := router.OwnerDeclaresGate("gates", args[0]), router.OwnerDeclaresGate("review", args[0])
		if inGates && inReview {
			return gateFailure(e, 6, "gate declared on both surfaces; specify --surface", nil)
		}
		surface = "gates"
		if inReview {
			surface = "review"
		}
		e.Surface = surface
	}
	e.Provider, _ = pm.OwnerForComponent(surface)
	if surface == "review" {
		e.Guidance = reviewGateGuidance
	}
	if !router.HasComponentProvider(surface) {
		return gateFailure(e, 5, "no active provider for selected component", map[string]any{"reason": "provider_unavailable"})
	}
	ctx := cmd.Context()
	// Leave the implicit limit to the selected transport for declared gates.
	if cmd.Flags().Changed("timeout") || surface != "gates" || router.WorkerGateDeclaration(args[0]).EvaluationTimeout == 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	evaluation, err := plugin.EvaluateGateComponent(ctx, router, surface, args[0], raw)
	if err != nil {
		err = plugin.NormalizeGateEvaluationError(err)
		var missing *plugin.GateNotFoundError
		var pe *plugin.ProtocolError
		if errors.As(err, &missing) {
			details := map[string]any{"provider": missing.Provider}
			if errors.As(err, &pe) {
				for key, value := range pe.Details {
					details[key] = value
				}
			}
			details["gate_name"] = missing.Gate
			details["available_gates"] = missing.Available
			return gateFailure(e, 3, missing.Error(), details)
		}
		if ctx.Err() == nil && errors.As(err, &pe) && pe.Code != "PLUGIN_CRASHED" && pe.Code != "TIMEOUT" {
			return classifyGateProtocolError(e, pe)
		}
		reason := gate.ClassifyEvaluationError(cmd.Context(), err)
		if reason == "" {
			reason = "plugin_disconnected"
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "evaluation_deadline"
		}
		return gateFailure(e, 5, err.Error(), map[string]any{"reason": reason})
	}
	e = gateResultEnvelope(e, evaluation.Result, evaluation.Raw)
	if !*e.Passed && !evaluation.Result.NotApplicable {
		return &gateCommandError{envelope: e, exit: 2}
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(e)
}

func classifyGateProtocolError(e gateEnvelope, pe *plugin.ProtocolError) error {
	if reason := gate.ClassifyEvaluationError(context.Background(), plugin.NormalizeGateEvaluationError(pe)); reason != "" {
		exit := 5
		details := make(map[string]any, len(pe.Details)+1)
		for k, v := range pe.Details {
			details[k] = v
		}
		details["reason"] = reason
		return gateFailure(e, exit, pe.Message, details)
	}

	exit := 7
	kind, _ := pe.Details["error_kind"].(string)
	switch {
	case kind == "gate_not_found" || pe.Code == "UNKNOWN_GATE":
		exit = 3
	case kind == "malformed_evidence":
		exit = 4
	case kind == "method_not_found" || pe.Code == "METHOD_NOT_FOUND" || pe.Code == "UNKNOWN_METHOD":
		exit = 6
	}
	return gateFailure(e, exit, pe.Message, pe.Details)
}

// gateResultEnvelope owns CLI presentation; protocol validation lives in plugin.
func gateResultEnvelope(e gateEnvelope, r *result.Result, raw json.RawMessage) gateEnvelope {
	e.Passed = &r.Passed
	e.Result = raw
	if r.Violations != nil {
		e.Violations = r.Violations
	}
	e.Status, e.Code = "passed", "GATE_PASSED"
	if r.NotApplicable {
		e.Status, e.Code = "not_applicable", "GATE_NOT_APPLICABLE"
	} else if !r.Passed {
		e.Status, e.Code = "failed", "GATE_FAILED"
	} else if r.EvaluationSkipped {
		guidance := "Evaluation skipped. This result supplies no evaluated pass evidence."
		if strings.TrimSpace(r.Reason) != "" {
			guidance += " " + r.Reason
		}
		e.Guidance = strings.TrimSpace(e.Guidance + " " + guidance)
	}
	return e
}

// gateEvidenceHelp resolves the operator's plugin enablement policy and renders
// the declared evidence contracts for the project. An unresolvable configuration
// must not present a disabled provider's contracts as available: it withholds
// plugin-specific evidence (the resolution warning names the error) and the help
// command still renders.
func gateEvidenceHelp() string {
	disabled, ok := resolveDisabledPluginSet(projectRoot())
	if !ok {
		return "Declared evidence contracts unavailable: plugin configuration could not be resolved."
	}
	return renderGateEvidenceHelp(discoverDaemonManifests(projectRoot()), disabled)
}

// Help uses declarations only; discovery never starts a provider or proves
// reachability. Rank/name selection matches ownership for these components.
func renderGateEvidenceHelp(discovered []plugin.DiscoveredPlugin, disabled map[string]struct{}) string {
	byName := map[string]plugin.DiscoveredPlugin{}
	for _, dp := range discovered {
		if dp.Manifest == nil {
			continue
		}
		if _, skip := disabled[dp.Manifest.Name]; skip {
			continue
		}
		old, ok := byName[dp.Manifest.Name]
		if !ok || plugin.PluginSourceRank(dp.Source) > plugin.PluginSourceRank(old.Source) {
			byName[dp.Manifest.Name] = dp
		}
	}
	var out strings.Builder
	out.WriteString("Declared evidence contracts (not proof of availability):\n")
	for _, component := range []string{"gates", "review"} {
		var candidates []plugin.DiscoveredPlugin
		for _, dp := range byName {
			c := dp.Manifest.Components.Get(component)
			if c != nil && c.Enabled {
				candidates = append(candidates, dp)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			a, b := candidates[i], candidates[j]
			if plugin.PluginSourceRank(a.Source) != plugin.PluginSourceRank(b.Source) {
				return plugin.PluginSourceRank(a.Source) > plugin.PluginSourceRank(b.Source)
			}
			return a.Manifest.Name < b.Manifest.Name
		})
		if len(candidates) == 0 {
			continue
		}
		m := candidates[0].Manifest
		fmt.Fprintf(&out, "%s provider declaration: %s\n", component, m.Name)
		if component == "review" {
			out.WriteString(reviewGateGuidance + "\n")
			continue
		}
		if m.Bundle != nil {
			for _, g := range m.Bundle.Gates {
				help := g.EvidenceHelp
				if help == "" {
					help = "Pass-through JSON object; consult the provider's evidence contract."
				}
				fmt.Fprintf(&out, "%s: %s\n", g.Name, help)
			}
		}
	}
	return out.String()
}

// gateStartupReason classifies only recorded boot causes, not unrelated errors
// joined by a caller. Any recorded startup timeout takes precedence.
func gateStartupReason(err error) string {
	var startup *app.PluginStartupError
	if !errors.As(err, &startup) {
		return "startup_failure"
	}
	if errors.Is(startup, plugin.ErrHandshakeTimeout) || errors.Is(startup, plugin.ErrStartupTimeout) {
		return "handshake_deadline"
	}
	return "activation_failure"
}
