package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/result"
)

// Item projects one gate or run finding. Unevaluated checks can also carry
// a remedy, without claiming that a violation was observed.
type Item struct {
	Action       *Action        `json:"-"` // In-process owner declaration, never accepted from a serialized report.
	RunID        string         `json:"run_id,omitempty"`
	Source       string         `json:"source"`
	Gate         string         `json:"gate"`
	BindingIndex int            `json:"binding_index"`
	Kind         string         `json:"kind"`
	Reason       string         `json:"reason,omitempty"`
	Diagnostic   string         `json:"diagnostic,omitempty"`
	Type         string         `json:"type,omitempty"`
	Description  string         `json:"description,omitempty"`
	Severity     string         `json:"severity,omitempty"`
	Remedy       *result.Remedy `json:"remedy,omitempty"`
}

func diagnostic(s string) string {
	var out strings.Builder
	for _, r := range s {
		if out.Len()+utf8.RuneLen(r) > 512 {
			break
		}
		if unicode.IsControl(r) {
			r = ' '
		}
		out.WriteRune(r)
	}
	return out.String()
}

func (b Binding) item(kind, reason, message string) Item {
	return Item{Source: "gate", Gate: b.Gate, BindingIndex: b.BindingIndex, Kind: kind, Reason: reason, Diagnostic: diagnostic(message)}
}

func observe(ctx context.Context, observer Observer, o Observation, d Declaration, found bool) ([]Item, error) {
	if !found {
		return []Item{o.item("not_evaluated", "observation_unsupported", "No read-only observer declared")}, nil
	}
	if d.Binding == o.Binding && d.Mode == Expensive && d.Remedy.Valid() {
		i := o.item("not_evaluated", "expensive", "Requires an explicit run")
		i.Remedy = d.Remedy
		return []Item{i}, nil
	}
	if !d.eligible(o.Binding) {
		return []Item{o.item("not_evaluated", "invalid_declaration", "Check the binding's observation mode and remedy")}, nil
	}

	child, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := observer.ObserveGate(child, o)
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if child.Err() != nil {
		err = child.Err()
	}
	if err != nil {
		reason := gate.ClassifyEvaluationError(ctx, err)
		if reason == "" {
			reason = "evaluation_error"
		}
		return []Item{o.item("not_evaluated", reason, err.Error())}, nil
	}
	if r.GateName != "" && r.GateName != o.Gate {
		return nil, &Refusal{Reason: "snapshot_mismatch", Diagnostic: "gate identity changed"}
	}
	if r.GateName == "" || !ValidVerdict(r) {
		return []Item{o.item("not_evaluated", "invalid_result", "Invalid gate disposition")}, nil
	}
	return o.findings(r), nil
}

// ValidVerdict checks the disposition without interpreting opaque details.
func ValidVerdict(r result.Result) bool {
	if r.NotApplicable && (!result.ValidNotApplicable(r.Passed, r.Reason, r.Violations) || len(r.ViolationAnnotations) != 0) {
		return false
	}
	if r.Passed && len(r.Violations) > 0 || r.EvaluationSkipped && !r.Passed || r.NoChangeValidated && (!r.Passed || r.EvaluationSkipped) {
		return false
	}
	if r.ViolationAnnotations != nil && len(r.ViolationAnnotations) != len(r.Violations) {
		return false
	}
	if len(r.Evidence) > 0 && (!r.Passed || r.EvaluationSkipped || !strings.HasPrefix(strings.TrimSpace(string(r.Evidence)), "{")) {
		return false
	}
	return result.ValidateDisputeAcknowledgements(r.DisputeAcknowledgements) == nil
}

func (b Binding) findings(r result.Result) []Item {
	gr := gate.GateResult{Passed: r.Passed, NotApplicable: r.NotApplicable, EvaluationSkipped: r.EvaluationSkipped, Reason: r.Reason, Violations: r.Violations}
	if gr.IsEvaluatedPass() || gr.IsNotApplicable() {
		return nil
	}
	if gr.EvaluationSkipped {
		return []Item{b.item("not_evaluated", "evaluation_skipped", "No evaluation performed")}
	}
	if len(r.Violations) == 0 {
		message := r.Reason
		if strings.TrimSpace(message) == "" {
			message = "Gate rejected the evidence"
		}
		return []Item{b.item("rejected", "rejected", message)}
	}
	items := make([]Item, 0, len(r.Violations))
	for _, v := range r.Violations {
		i := b.item("violation", "", "")
		if v.Remedy != nil && !v.Remedy.Valid() {
			v.Remedy = nil
			i.Reason = "invalid_remedy"
		}
		i.Type, i.Description, i.Severity, i.Remedy = v.Type, v.Description, v.Severity, v.Remedy
		items = append(items, i)
	}
	return items
}

// MarshalJSON keeps ordinal zero on gate findings without inventing a gate for runs.
func (i Item) MarshalJSON() ([]byte, error) {
	type plain Item
	if i.Source != "run" {
		return json.Marshal(plain(i))
	}
	return json.Marshal(struct {
		plain
		Gate         string `json:"gate,omitempty"`
		BindingIndex *int   `json:"binding_index,omitempty"`
	}{plain: plain(i)})
}
