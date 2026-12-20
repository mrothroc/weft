// Package reconcile reports observations on the first edge toward a target.
// It never runs transitions or executes suggested commands.
package reconcile

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/transition"
)

type Request struct {
	Entity entity.Ref `json:"entity"`
	Target string     `json:"target"`
}

type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// BindingIndex counts occurrences on this edge, including repeated names.
type Binding struct {
	Edge
	BindingIndex int    `json:"binding_index"`
	Gate         string `json:"gate"`
}

type Mode string

const (
	ObserveOnly Mode = "observe_only"
	Expensive   Mode = "expensive"
)

type Declaration struct {
	Binding
	Mode   Mode           `json:"mode"`
	Remedy *result.Remedy `json:"remedy,omitempty"`
}

type Identity struct {
	Entity           entity.Ref `json:"entity"`
	Revision         string     `json:"revision"`
	DefinitionSHA256 string     `json:"definition_sha256"`
}

// Snapshot describes a single owner-authorized read, including the original
// bytes of the process against which the owner mapped Current.
type Snapshot struct {
	Identity
	Current     string        `json:"current"`
	ProcessName string        `json:"process_name"`
	ProcessYAML string        `json:"process_yaml"`
	Bindings    []Declaration `json:"bindings"`
}

type Observation struct {
	Identity
	Binding
}

// Observer offers only read operations. ObserveGate must honor its deadline,
// return safe diagnostic text, and signal authority or snapshot loss with
// a Refusal. Ordinary errors describe a single unavailable evaluation.
type Observer interface {
	Snapshot(context.Context, entity.Ref) (Snapshot, error)
	ObserveGate(context.Context, Observation) (result.Result, error)
}

type Report struct {
	Version int `json:"version"`
	Request
	ProcessName string `json:"process_name"`
	Current     string `json:"current"`
	Status      string `json:"status"`
	Next        *Edge  `json:"next,omitempty"`
	Items       []Item `json:"items"`
}

// Refusal invalidates the entire inquiry, including any earlier observations.
type Refusal struct {
	Reason     string `json:"reason"`
	Diagnostic string `json:"diagnostic"`
	Cause      error  `json:"-"`
}

func (r *Refusal) Error() string { return r.Reason + ": " + r.Diagnostic }
func (r *Refusal) Unwrap() error { return r.Cause }

// Definition validates the owner's process bytes before path or binding lookup.
func (s Snapshot) Definition(ref entity.Ref) (*process.ProcessDefinition, error) {
	if s.Entity != ref || strings.TrimSpace(s.Revision) == "" || fmt.Sprintf("%x", sha256.Sum256([]byte(s.ProcessYAML))) != s.DefinitionSHA256 {
		return nil, &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the entity and definition"}
	}
	def, err := process.ParseAndValidate([]byte(s.ProcessYAML), "observation")
	if err != nil {
		return nil, &Refusal{Reason: "invalid_definition", Diagnostic: "check the owner's process definition", Cause: err}
	}
	if def.Name != s.ProcessName {
		return nil, &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the resolved process"}
	}
	return def, nil
}

// CheckObservation is the provider-side check against a fresh authorized
// snapshot. The provider must keep the revision stable through the read.
func (s Snapshot) CheckObservation(o Observation) error {
	def, err := s.Definition(o.Entity)
	if err != nil {
		return err
	}
	if o.Identity != s.Identity || o.From != s.Current || !process.NewStateMachine(def).IsLegalTransition(o.From, o.To) {
		return &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the observation"}
	}
	names := transition.BoundGates(def, o.From, o.To)
	if o.BindingIndex < 0 || o.BindingIndex >= len(names) || names[o.BindingIndex] != o.Gate {
		return &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the gate binding"}
	}
	if s.declarations(o.Edge)[o.BindingIndex].eligible(o.Binding) {
		return nil
	}
	return &Refusal{Reason: "observation_unsupported", Diagnostic: "binding has no safe observer"}
}

// Duplicate declarations for an occurrence cannot confer eligibility.
func (s Snapshot) declarations(e Edge) map[int]Declaration {
	out := make(map[int]Declaration)
	for _, d := range s.Bindings {
		if d.Edge != e {
			continue
		}
		i := d.BindingIndex
		if _, exists := out[i]; exists {
			out[i] = Declaration{}
			continue
		}
		out[i] = d
	}
	return out
}

func (d Declaration) eligible(b Binding) bool {
	return d.Binding == b && d.Mode == ObserveOnly && d.Remedy == nil
}

// Run returns a nil report on refusal. Even an empty report describes only
// this snapshot, never authorization to advance.
func Run(ctx context.Context, req Request, observer Observer) (*Report, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(req.Entity.Kind)) == "" || strings.TrimSpace(req.Entity.ID) == "" || strings.TrimSpace(req.Target) == "" || observer == nil {
		return nil, &Refusal{Reason: "invalid_request", Diagnostic: "provide entity kind, id, target and observer"}
	}
	s, err := observer.Snapshot(ctx, req.Entity)
	if err != nil {
		if _, ok := errors.AsType[*Refusal](err); ok {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Refusal{Reason: "snapshot_unavailable", Diagnostic: "check the observation provider and retry", Cause: err}
	}
	def, err := s.Definition(req.Entity)
	if err != nil {
		return nil, err
	}
	next, err := firstHop(ctx, process.NewStateMachine(def), s.Current, req.Target)
	if err != nil {
		return nil, err
	}
	report := &Report{
		Version: 1, Request: req, ProcessName: s.ProcessName, Current: s.Current,
		Next: next, Status: "at_target", Items: []Item{},
	}
	if next != nil {
		report.Status = "next_transition"
		declarations := s.declarations(*next)
		for i, name := range transition.BoundGates(def, next.From, next.To) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			b := Binding{Edge: *next, BindingIndex: i, Gate: name}
			d, found := declarations[i]
			items, err := observe(ctx, observer, Observation{Identity: s.Identity, Binding: b}, d, found)
			if err != nil {
				return nil, err
			}
			report.Items = append(report.Items, items...)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return report, nil
}

type graph interface {
	States() []string
	IsValidState(string) bool
	IsLegalTransition(string, string) bool
}

// StateMachine.States is sorted. FIFO discovery therefore breaks shortest
// path ties lexically. Mark on enqueue, so each state expands at most once.
func firstHop(ctx context.Context, sm graph, from, target string) (*Edge, error) {
	if !sm.IsValidState(from) {
		return nil, &Refusal{Reason: "unknown_current", Diagnostic: fmt.Sprintf("check mapped state %q", from)}
	}
	if !sm.IsValidState(target) {
		return nil, &Refusal{Reason: "unknown_target", Diagnostic: fmt.Sprintf("choose a declared target instead of %q", target)}
	}
	if from == target {
		return nil, nil
	}
	states := sm.States()
	queue := []string{from}
	first := map[string]string{from: from}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current := queue[0]
		queue = queue[1:]
		for _, to := range states {
			if _, seen := first[to]; seen || !sm.IsLegalTransition(current, to) {
				continue
			}
			hop := first[current]
			if current == from {
				hop = to
			}
			if to == target {
				return &Edge{From: from, To: hop}, nil
			}
			first[to] = hop
			queue = append(queue, to)
		}
	}
	return nil, &Refusal{Reason: "unreachable_target", Diagnostic: fmt.Sprintf("choose a target reachable from %q, cannot reach %q", from, target)}
}
