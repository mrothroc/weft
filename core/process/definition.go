package process

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/gate"
)

// ProcessDefinition represents a declarative process definition loaded from YAML.
// It describes states, transitions, gates, preconditions, and operational parameters
// for a workflow process.
type ProcessDefinition struct {
	Name        string `yaml:"-"`
	Version     string `yaml:"-"`
	Description string `yaml:"-"`

	States      map[string]State    `yaml:"-"`
	Initial     string              `yaml:"-"`
	Transitions map[string][]string `yaml:"-"`
	Universal   []string            `yaml:"-"`

	GateBindings  []GateBinding         `yaml:"-"`
	Preconditions []PreconditionBinding `yaml:"-"`
	Gates         map[string]GateConfig `yaml:"-"`

	Hints       map[string]string  `yaml:"-"`
	Escalations []EscalationPolicy `yaml:"-"`
	Params      ProcessParams      `yaml:"-"`
}

// Terminal-kind metadata values. A terminal state declares which kind it is so
// the generic engine can order success-like terminals before failure-like ones
// WITHOUT inferring meaning from the state's name.
const (
	TerminalKindSuccess = "success"
	TerminalKindFailure = "failure"
)

// State represents a single state in the process workflow.
//
// Neutral execution metadata (claimable / claim_target / terminal_kind /
// terminal_order) lets the generic engine derive behavior from DECLARED data
// instead of inferring it from domain-shaped state names. Domain workflows are
// responsible for declaring this metadata on their states; core never matches
// state names like "claimed" or "cancelled".
type State struct {
	// StatusProjection is an opaque plugin status for a runner-internal route.
	// Core carries it without mapping status vocabulary or interpreting aliases.
	StatusProjection    string          `yaml:"status_projection,omitempty"`
	Name                string          `yaml:"name"`
	Terminal            bool            `yaml:"terminal"`
	ExecutorAction      string          `yaml:"executor_action,omitempty"`
	PromptTemplate      string          `yaml:"prompt_template,omitempty"`
	PromptSections      *PromptSections `yaml:"prompt_sections,omitempty"`
	RetryPromptSections *PromptSections `yaml:"retry_prompt_sections,omitempty"`
	EscalationState     string          `yaml:"escalation_state,omitempty"`
	EscalationHandler   string          `yaml:"escalation_handler,omitempty"`
	RetryPrompt         string          `yaml:"retry_prompt,omitempty"`

	Execution    *ExecutionSettings `yaml:"execution,omitempty"`
	Outputs      []OutputArtifact   `yaml:"outputs,omitempty"`
	ArtifactHook *ArtifactHook      `yaml:"artifact_hook,omitempty"`

	// Claimable declares that a task in this state may be claimed for work.
	Claimable bool `yaml:"claimable,omitempty"`
	// ClaimTarget is the state a claim transitions the task INTO. Declared for
	// workflows that move a claimed task to a distinct working state; advisory
	// metadata (callers key claim eligibility off Claimable membership).
	ClaimTarget string `yaml:"claim_target,omitempty"`
	// TerminalKind classifies a terminal state as "success" or "failure". It is
	// REQUIRED on every terminal state — the parser fails loudly otherwise — so
	// the engine never guesses success-vs-failure from the state name.
	TerminalKind string `yaml:"terminal_kind,omitempty"`
	// TerminalOrder breaks ties between terminals of the same kind for
	// deterministic selection (lower sorts first). Defaults to 0.
	TerminalOrder int `yaml:"terminal_order,omitempty"`
}

// ClaimableStates returns the states from which a task can be claimed.
//
// Eligibility is read from the declared State.Claimable metadata — there is NO
// inference from state names or transition edges to a hardcoded "claimed"
// state. A workflow that wants its initial state to be claimable must declare
// `claimable: true` on it.
func (pd *ProcessDefinition) ClaimableStates() map[string]bool {
	result := make(map[string]bool)
	for name, state := range pd.States {
		if state.Claimable {
			result[name] = true
		}
	}
	return result
}

// TerminalStates returns the names of all terminal states in the process,
// success-kind terminals before failure-kind ones, each group ordered by the
// declared TerminalOrder (ties broken by name for stable output).
//
// Classification and ordering read the declared State.TerminalKind /
// State.TerminalOrder metadata only — there is NO name switch (the former
// `case "cancelled", "failed", ...` inference is gone). The parser guarantees
// every terminal state carries a valid terminal_kind, so this method never has
// to guess.
func (pd *ProcessDefinition) TerminalStates() []string {
	var success, failure []State
	for _, state := range pd.States {
		if !state.Terminal {
			continue
		}
		if state.TerminalKind == TerminalKindFailure {
			failure = append(failure, state)
		} else {
			success = append(success, state)
		}
	}
	sortTerminals(success)
	sortTerminals(failure)

	out := make([]string, 0, len(success)+len(failure))
	for _, s := range success {
		out = append(out, s.Name)
	}
	for _, s := range failure {
		out = append(out, s.Name)
	}
	return out
}

// sortTerminals orders terminal states by declared TerminalOrder, breaking ties
// by name so the result is deterministic regardless of map iteration order.
func sortTerminals(states []State) {
	sort.Slice(states, func(i, j int) bool {
		if states[i].TerminalOrder != states[j].TerminalOrder {
			return states[i].TerminalOrder < states[j].TerminalOrder
		}
		return states[i].Name < states[j].Name
	})
}

// WorkStates returns states that require executor work.
// A state requires executor work when it carries an explicit executor_action
// declaration in the process YAML. Processes that predate executor_action must
// be updated to declare executor_action explicitly — name-based inference was
// removed in R2.5 to keep the generic workflow engine free of domain vocabulary.
func (pd *ProcessDefinition) WorkStates() map[string]bool {
	result := make(map[string]bool)
	for name, state := range pd.States {
		if state.ExecutorAction != "" {
			result[name] = true
		}
	}
	return result
}

// FirstValidTarget prefers a legal preferred edge (including a universal edge),
// then returns the first legal target in the declared transition order.
func FirstValidTarget(def *ProcessDefinition, sm *StateMachine, from, preferred string) (string, bool) {
	if preferred != "" && sm.IsLegalTransition(from, preferred) {
		return preferred, true
	}
	targets := def.Transitions[from]
	for _, to := range targets {
		if sm.IsLegalTransition(from, to) {
			return to, true
		}
	}
	return "", false
}

// DefaultOnUnavailable is the policy for an absent value or a zero-value binding.
const DefaultOnUnavailable = "escalate"

// AllowUnresolvedRequirement describes the parser's required reason value.
const AllowUnresolvedRequirement = "a nonblank string reason"

// AcceptedOnUnavailable returns the accepted policies in diagnostic order.
// Each call returns a fresh slice so callers cannot change parser behavior.
func AcceptedOnUnavailable() []string {
	return []string{"escalate", "fail", "pass", gate.OnUnavailableAllowIfUnresolved}
}

// GateBinding associates a gate with a specific state transition.
type GateBinding struct {
	// Options contains the evaluator-owned extension members of this occurrence.
	Options       json.RawMessage `json:"options,omitempty" yaml:"-"`
	OnUnavailable string          `yaml:"-"`
	// AllowUnresolved records the author's reason for bypassing static inventory membership.
	AllowUnresolved string `yaml:"-"`
	From            string `yaml:"-"`
	To              string `yaml:"-"`
	Gate            string `yaml:"-"`
	Auto            bool   `yaml:"-"`
}

// UnavailablePolicy returns the binding policy, including the programmatic zero default.
func (b GateBinding) UnavailablePolicy() string {
	if b.OnUnavailable == "" {
		return DefaultOnUnavailable
	}
	return b.OnUnavailable
}

// PreconditionBinding associates a precondition check with a specific state transition.
type PreconditionBinding struct {
	From  string `yaml:"-"`
	To    string `yaml:"-"`
	Check string `yaml:"-"`
}

// GateConfig retains provider-workflow metadata for compatibility. It does not
// construct gate implementations. Project process files require empty bodies;
// other tiers validate metadata, with stochastic opt-in interpreted by the provider.
type GateConfig struct {
	Deterministic []string             `yaml:"deterministic"`
	Stochastic    []StochasticProvider `yaml:"stochastic"`
	Dimensions    map[string]float64   `yaml:"dimensions"`
	Threshold     float64              `yaml:"threshold"`
}

// StochasticProvider represents an external review provider endpoint.
type StochasticProvider struct {
	Endpoint string `yaml:"endpoint"`
	Regime   string `yaml:"regime"`
}

// ProcessParams holds operational parameters for the process.
type ProcessParams struct {
	ClaimTimeout         time.Duration `yaml:"-"`
	MaxAttempts          int           `yaml:"-"`
	PoisonTaskEscalation bool          `yaml:"-"`
}

// EscalationPolicy defines a structured escalation rule triggered by repeated
// gate failures. Policies are capability-aware, not engine-specific: they
// express what capability is needed, allowing the resolver to find a matching
// executor at runtime.
type EscalationPolicy struct {
	Gate          string `yaml:"gate"`
	AfterAttempts int    `yaml:"after_attempts"`
	Need          string `yaml:"need"`
	Strategy      string `yaml:"strategy"`
	Message       string `yaml:"message"`
}

// validStrategies defines the allowed values for EscalationPolicy.Strategy.
var validStrategies = map[string]bool{
	"different_engine":  true,
	"matching_strength": true,
	"verification":      true,
}

// preconditionKey is a composite key for deduplicating (from, to, check) triplets.
type preconditionKey struct {
	from, to, check string
}

// rawDocument is the top-level YAML structure used for unmarshaling.
type rawDocument struct {
	Process struct {
		Name        string `yaml:"name"`
		Version     string `yaml:"version"`
		Description string `yaml:"description"`
	} `yaml:"process"`
	States               []State               `yaml:"states"`
	Initial              string                `yaml:"initial"`
	Transitions          []rawTransition       `yaml:"transitions"`
	UniversalTransitions []string              `yaml:"universal_transitions"`
	GateBindings         []rawGateBinding      `yaml:"gate_bindings"`
	Preconditions        []rawPrecondition     `yaml:"preconditions"`
	Gates                map[string]GateConfig `yaml:"gates"`
	Hints                map[string]string     `yaml:"hints"`
	Escalation           []EscalationPolicy    `yaml:"escalation"`
	Params               rawParams             `yaml:"params"`
}

type rawTransition struct {
	From string   `yaml:"from"`
	To   []string `yaml:"to"`
}

type rawGateBinding struct {
	Extensions map[string]yaml.Node `yaml:",inline"`
	Transition struct {
		From string `yaml:"from"`
		To   string `yaml:"to"`
	} `yaml:"transition"`
	Gate            string    `yaml:"gate"`
	Auto            bool      `yaml:"auto"`
	AllowUnresolved yaml.Node `yaml:"allow_unresolved"`
	OnUnavailable   yaml.Node `yaml:"on_unavailable"`
}

type rawPrecondition struct {
	Transition struct {
		From string `yaml:"from"`
		To   string `yaml:"to"`
	} `yaml:"transition"`
	Check string `yaml:"check"`
}

type rawParams struct {
	ClaimTimeout         string `yaml:"claim_timeout"`
	MaxAttempts          int    `yaml:"max_attempts"`
	PoisonTaskEscalation bool   `yaml:"poison_task_escalation"`
}

// YAMLSyntaxError identifies a failure to parse the YAML document.
type YAMLSyntaxError struct{ Err error }

func (e *YAMLSyntaxError) Error() string { return e.Err.Error() }
func (e *YAMLSyntaxError) Unwrap() error { return e.Err }

// ParseProcessYAML parses a YAML byte slice into a ProcessDefinition.
// It returns an error if the YAML is invalid, empty, or missing required fields.
func ParseProcessYAML(data []byte) (*ProcessDefinition, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("process definition: empty YAML input")
	}

	var raw rawDocument
	if err := yaml.Unmarshal(data, &raw); err != nil {
		var typeErr *yaml.TypeError
		if !errors.As(err, &typeErr) {
			err = &YAMLSyntaxError{Err: err}
		}
		return nil, fmt.Errorf("process definition: invalid YAML: %w", err)
	}

	if raw.Process.Name == "" {
		return nil, fmt.Errorf("process definition: missing process name")
	}
	if raw.Initial == "" {
		return nil, fmt.Errorf("process definition: missing initial state")
	}
	if len(raw.States) == 0 {
		return nil, fmt.Errorf("process definition: no states defined")
	}

	if err := validateUniversalTransitions(raw.UniversalTransitions); err != nil {
		return nil, err
	}
	if err := validateGateConfigs(raw.Gates); err != nil {
		return nil, err
	}

	def := &ProcessDefinition{
		Name:        raw.Process.Name,
		Version:     raw.Process.Version,
		Description: raw.Process.Description,
		Initial:     raw.Initial,
		Universal:   initStringSlice(raw.UniversalTransitions),
		Gates:       initGates(raw.Gates),
		Hints:       initStringMap(raw.Hints),
	}

	var err error
	if def.States, err = parseStates(raw.States); err != nil {
		return nil, err
	}
	if def.Transitions, err = parseTransitions(raw.Transitions); err != nil {
		return nil, err
	}
	if def.GateBindings, err = parseGateBindings(raw.GateBindings); err != nil {
		return nil, err
	}
	if def.Preconditions, err = parsePreconditions(raw.Preconditions); err != nil {
		return nil, err
	}
	if def.Escalations, err = parseEscalations(raw.Escalation); err != nil {
		return nil, err
	}
	if def.Params, err = parseParams(raw.Params); err != nil {
		return nil, err
	}

	return def, nil
}

func validateUniversalTransitions(universal []string) error {
	seen := make(map[string]bool, len(universal))
	for i, u := range universal {
		if u == "" {
			return fmt.Errorf("process definition: universal transition %d has empty state name", i)
		}
		if seen[u] {
			return fmt.Errorf("process definition: duplicate universal transition %q", u)
		}
		seen[u] = true
	}
	return nil
}

func validateGateConfigs(gates map[string]GateConfig) error {
	for name, gc := range gates {
		if name == "" {
			return fmt.Errorf("process definition: gate with empty name")
		}
		for j, d := range gc.Deterministic {
			if d == "" {
				return fmt.Errorf("process definition: gate %q deterministic check %d has empty name", name, j)
			}
		}
		for j, sp := range gc.Stochastic {
			if sp.Endpoint == "" {
				return fmt.Errorf("process definition: gate %q stochastic provider %d has empty endpoint", name, j)
			}
			if sp.Regime == "" {
				return fmt.Errorf("process definition: gate %q stochastic provider %d has empty regime", name, j)
			}
		}
		for dimName := range gc.Dimensions {
			if dimName == "" {
				return fmt.Errorf("process definition: gate %q has dimension with empty name", name)
			}
		}
	}
	return nil
}

func parseStates(raw []State) (map[string]State, error) {
	states := make(map[string]State, len(raw))
	for i, s := range raw {
		if s.Name == "" {
			return nil, fmt.Errorf("process definition: state %d has empty name", i)
		}
		if _, exists := states[s.Name]; exists {
			return nil, fmt.Errorf("process definition: duplicate state name %q", s.Name)
		}
		if err := validateStateMetadata(s); err != nil {
			return nil, err
		}
		states[s.Name] = s
	}
	if err := validateExecutionReferences(states); err != nil {
		return nil, err
	}
	return states, nil
}

// validateStateMetadata enforces the neutral execution-metadata contract that
// replaced name inference: every terminal state MUST declare a valid
// terminal_kind (success|failure), and terminal_kind must not appear on a
// non-terminal state. Failing loudly here is deliberate — a terminal state
// without terminal_kind would otherwise force the engine back into guessing
// success-vs-failure from the state name.
func validateStateMetadata(s State) error {
	if err := ValidateArtifacts(s); err != nil {
		return err
	}
	for _, p := range []*PromptSections{s.PromptSections, s.RetryPromptSections} {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("state %q: %w", s.Name, err)
		}
	}
	if s.Terminal {
		switch s.TerminalKind {
		case TerminalKindSuccess, TerminalKindFailure:
			// ok
		case "":
			return fmt.Errorf("process definition: terminal state %q must declare terminal_kind (success|failure)", s.Name)
		default:
			return fmt.Errorf("process definition: terminal state %q has invalid terminal_kind %q (must be success|failure)", s.Name, s.TerminalKind)
		}
	} else if s.TerminalKind != "" {
		return fmt.Errorf("process definition: non-terminal state %q must not declare terminal_kind", s.Name)
	}
	return nil
}

func parseTransitions(raw []rawTransition) (map[string][]string, error) {
	transitions := make(map[string][]string, len(raw))
	for i, t := range raw {
		if t.From == "" {
			return nil, fmt.Errorf("process definition: transition %d has empty 'from' state", i)
		}
		if len(t.To) == 0 {
			return nil, fmt.Errorf("process definition: transition from %q has empty target list", t.From)
		}
		seen := make(map[string]bool, len(t.To))
		for j, target := range t.To {
			if target == "" {
				return nil, fmt.Errorf("process definition: transition from %q target %d has empty state", t.From, j)
			}
			if seen[target] {
				return nil, fmt.Errorf("process definition: transition from %q has duplicate target %q", t.From, target)
			}
			seen[target] = true
		}
		if _, exists := transitions[t.From]; exists {
			return nil, fmt.Errorf("process definition: duplicate transition from state %q", t.From)
		}
		transitions[t.From] = t.To
	}
	return transitions, nil
}

// Inspect keys before YAML can coerce them into the inline string map.
func (b *rawGateBinding) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("gate binding must be an object")
	}
	for i := 0; i < len(node.Content); i += 2 {
		k := node.Content[i]
		if k.Tag != "!!str" {
			return fmt.Errorf("gate binding keys must be strings at line %d", k.Line)
		}
		for _, field := range []string{"transition", "gate", "auto", "allow_unresolved", "on_unavailable"} {
			if k.Value != field && strings.EqualFold(k.Value, field) {
				return fmt.Errorf("gate binding field %q conflicts with %q", k.Value, field)
			}
		}
	}
	type plain rawGateBinding
	return node.Decode((*plain)(b))
}

// Preserve JSON types. In particular, a number must never become a string
// merely because the receiving provider expects a string.
func validateOptionValue(n *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode, yaml.SequenceNode:
		if n.Kind == yaml.MappingNode && n.Tag != "!!map" || n.Kind == yaml.SequenceNode && n.Tag != "!!seq" {
			return fmt.Errorf("expected a JSON collection at line %d", n.Line)
		}
		for i, child := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 0 && child.Tag != "!!str" {
				return fmt.Errorf("option keys must be strings")
			}
			if err := validateOptionValue(child); err != nil {
				return err
			}
		}
		return nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str", "!!int", "!!float", "!!bool", "!!null":
			return nil
		}
	}
	return fmt.Errorf("expected a JSON value at line %d", n.Line)
}

func bindingOptions(fields map[string]yaml.Node) (json.RawMessage, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	obj := make(map[string]any, len(fields))
	for k, n := range fields {
		if err := validateOptionValue(&n); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		// Decode checks duplicate keys, including nested mappings.
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		obj[k] = v
	}
	return json.Marshal(obj)
}

func parseGateBindings(raw []rawGateBinding) ([]GateBinding, error) {
	type bindingKey struct{ from, to, gate string }
	seen := make(map[bindingKey]bool, len(raw))
	bindings := make([]GateBinding, len(raw))
	for i, gb := range raw {
		if gb.Transition.From == "" || gb.Transition.To == "" {
			return nil, fmt.Errorf("process definition: gate binding %d has empty from or to state", i)
		}
		if gb.Gate == "" {
			return nil, fmt.Errorf("process definition: gate binding %d has empty gate name", i)
		}
		policy := DefaultOnUnavailable
		if gb.OnUnavailable.Kind != 0 {
			n := gb.OnUnavailable
			if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || !slices.Contains(AcceptedOnUnavailable(), n.Value) {
				values := AcceptedOnUnavailable()
				if len(values) > 1 {
					values[len(values)-1] = "or " + values[len(values)-1]
				}
				return nil, fmt.Errorf("process definition: gate binding %d on_unavailable must be %s", i, strings.Join(values, ", "))
			}
			policy = n.Value
		}
		reason := ""
		if gb.AllowUnresolved.Kind != 0 {
			if gb.AllowUnresolved.Kind != yaml.ScalarNode || gb.AllowUnresolved.Tag != "!!str" || strings.TrimSpace(gb.AllowUnresolved.Value) == "" {
				return nil, fmt.Errorf("process definition: gate binding %d allow_unresolved must be %s", i, AllowUnresolvedRequirement)
			}
			reason = strings.TrimSpace(gb.AllowUnresolved.Value)
		}
		// Allow multiple gates on the same transition (run in YAML order).
		// Only reject exact duplicates (same from+to+gate).
		bk := bindingKey{gb.Transition.From, gb.Transition.To, gb.Gate}
		if seen[bk] {
			return nil, fmt.Errorf("process definition: duplicate gate binding %q for transition %q->%q", gb.Gate, gb.Transition.From, gb.Transition.To)
		}
		seen[bk] = true
		options, err := bindingOptions(gb.Extensions)
		if err != nil {
			return nil, fmt.Errorf("gate_bindings[%d] %q on %q -> %q: %w", i, gb.Gate, gb.Transition.From, gb.Transition.To, err)
		}
		bindings[i] = GateBinding{
			Options:         options,
			OnUnavailable:   policy,
			AllowUnresolved: reason,
			From:            gb.Transition.From,
			To:              gb.Transition.To,
			Gate:            gb.Gate,
			Auto:            gb.Auto,
		}
	}
	return bindings, nil
}

func parsePreconditions(raw []rawPrecondition) ([]PreconditionBinding, error) {
	seen := make(map[preconditionKey]bool, len(raw))
	preconditions := make([]PreconditionBinding, len(raw))
	for i, p := range raw {
		if p.Transition.From == "" || p.Transition.To == "" {
			return nil, fmt.Errorf("process definition: precondition %d has empty from or to state", i)
		}
		if p.Check == "" {
			return nil, fmt.Errorf("process definition: precondition %d has empty check name", i)
		}
		key := preconditionKey{p.Transition.From, p.Transition.To, p.Check}
		if seen[key] {
			return nil, fmt.Errorf("process definition: duplicate precondition %q for transition %q->%q", p.Check, p.Transition.From, p.Transition.To)
		}
		seen[key] = true
		preconditions[i] = PreconditionBinding{
			From:  p.Transition.From,
			To:    p.Transition.To,
			Check: p.Check,
		}
	}
	return preconditions, nil
}

// escalationKey is a composite key for deduplicating (gate, after_attempts) pairs.
type escalationKey struct {
	gate          string
	afterAttempts int
}

func parseEscalations(raw []EscalationPolicy) ([]EscalationPolicy, error) {
	if len(raw) == 0 {
		return []EscalationPolicy{}, nil
	}
	seen := make(map[escalationKey]bool, len(raw))
	result := make([]EscalationPolicy, len(raw))
	for i, ep := range raw {
		if ep.Gate == "" {
			return nil, fmt.Errorf("process definition: escalation policy %d has empty gate", i)
		}
		if ep.AfterAttempts <= 0 {
			return nil, fmt.Errorf("process definition: escalation policy %d has invalid after_attempts %d (must be > 0)", i, ep.AfterAttempts)
		}
		if ep.Need == "" {
			return nil, fmt.Errorf("process definition: escalation policy %d has empty need", i)
		}
		if !validStrategies[ep.Strategy] {
			return nil, fmt.Errorf("process definition: escalation policy %d has invalid strategy %q (must be one of: different_engine, matching_strength, verification)", i, ep.Strategy)
		}
		key := escalationKey{ep.Gate, ep.AfterAttempts}
		if seen[key] {
			return nil, fmt.Errorf("process definition: duplicate escalation policy for gate %q after %d attempts", ep.Gate, ep.AfterAttempts)
		}
		seen[key] = true
		result[i] = ep
	}
	return result, nil
}

func parseParams(raw rawParams) (ProcessParams, error) {
	if raw.MaxAttempts < 0 {
		return ProcessParams{}, fmt.Errorf("process definition: max_attempts must be non-negative, got %d", raw.MaxAttempts)
	}
	params := ProcessParams{
		MaxAttempts:          raw.MaxAttempts,
		PoisonTaskEscalation: raw.PoisonTaskEscalation,
	}
	if raw.ClaimTimeout != "" {
		d, err := time.ParseDuration(raw.ClaimTimeout)
		if err != nil {
			return ProcessParams{}, fmt.Errorf("process definition: invalid claim_timeout %q: %w", raw.ClaimTimeout, err)
		}
		params.ClaimTimeout = d
	}
	return params, nil
}

// initGates ensures every GateConfig has a non-nil Dimensions map.
func initGates(gates map[string]GateConfig) map[string]GateConfig {
	if gates == nil {
		return make(map[string]GateConfig)
	}
	for name, gc := range gates {
		modified := false
		if gc.Dimensions == nil {
			gc.Dimensions = make(map[string]float64)
			modified = true
		}
		if gc.Deterministic == nil {
			gc.Deterministic = []string{}
			modified = true
		}
		if gc.Stochastic == nil {
			gc.Stochastic = []StochasticProvider{}
			modified = true
		}
		if modified {
			gates[name] = gc
		}
	}
	return gates
}

func initStringSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func initStringMap(m map[string]string) map[string]string {
	if m == nil {
		return make(map[string]string)
	}
	return m
}

// ExecutionSettings selects invocation settings for an opaque work state.
type ExecutionSettings struct {
	MaxRevisionRounds int               `yaml:"max_revision_rounds,omitempty"`
	ExecutionTimeout  *time.Duration    `yaml:"execution_timeout,omitempty"`
	Engine            string            `yaml:"engine,omitempty"`
	Model             string            `yaml:"model,omitempty"`
	Options           map[string]string `yaml:"options,omitempty"`
	SessionAffinity   string            `yaml:"session_affinity,omitempty"`
	IndependentOf     string            `yaml:"independent_of,omitempty"`
	ContextTransfer   string            `yaml:"context_transfer,omitempty"`
	FallbackModels    []FallbackModel   `yaml:"fallback_models,omitempty"`
	CapacityFallback  *CapacityFallback `yaml:"capacity_fallback,omitempty"`
	ModelSet          bool              `yaml:"-" json:"-"`
	FallbackModelsSet bool              `yaml:"-" json:"-"`
}

type FallbackModel struct {
	Model   string            `yaml:"model"`
	Options map[string]string `yaml:"options,omitempty"`
}

type CapacityFallback struct {
	AfterConsecutiveFailures int    `yaml:"after_consecutive_failures,omitempty"`
	AfterElapsed             string `yaml:"after_elapsed,omitempty"`
}

func (s *State) UnmarshalYAML(n *yaml.Node) error {
	type plain State
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == "status_projection" {
				value := n.Content[i+1]
				if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || strings.TrimSpace(value.Value) == "" {
					return fmt.Errorf("status_projection must name a nonempty status")
				}
			}
			if (n.Content[i].Value == "execution" || n.Content[i].Value == "outputs" || n.Content[i].Value == "artifact_hook") && n.Content[i+1].Tag == "!!null" {
				return fmt.Errorf("%s must not be null", n.Content[i].Value)
			}
		}
	}
	var decoded plain
	if err := n.Decode(&decoded); err != nil {
		return err
	}
	*s = State(decoded)
	return ValidateArtifacts(*s)
}

func executionFields(n *yaml.Node, allowed ...string) (map[string]*yaml.Node, error) {
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("execution configuration must be a mapping")
	}
	fields := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Tag != "!!str" || !slices.Contains(allowed, key.Value) {
			return nil, fmt.Errorf("unknown execution field %q", key.Value)
		}
		if _, ok := fields[key.Value]; ok {
			return nil, fmt.Errorf("duplicate execution field %q", key.Value)
		}
		if value.Tag == "!!null" {
			return nil, fmt.Errorf("execution.%s must not be null", key.Value)
		}
		fields[key.Value] = value
	}
	return fields, nil
}

func executionString(n *yaml.Node) (string, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", fmt.Errorf("execution value must be a string")
	}
	return n.Value, nil
}

func executionOptions(n *yaml.Node) (map[string]string, error) {
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("execution.options must be a string mapping")
	}
	options := map[string]string{}
	for i := 0; i < len(n.Content); i += 2 {
		key, err := executionString(n.Content[i])
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("execution option key is blank")
		}
		if _, ok := options[key]; ok {
			return nil, fmt.Errorf("duplicate execution option %q", key)
		}
		value, err := executionString(n.Content[i+1])
		if err != nil {
			return nil, err
		}
		options[key] = value
	}
	return options, nil
}

func (e *ExecutionSettings) UnmarshalYAML(n *yaml.Node) error {
	fields, err := executionFields(n, "engine", "model", "options", "execution_timeout", "max_revision_rounds", "session_affinity", "independent_of", "context_transfer", "fallback_models", "capacity_fallback")
	if err != nil {
		return err
	}
	*e = ExecutionSettings{}
	for key, node := range fields {
		switch key {
		case "execution_timeout":
			value, parseErr := executionString(node)
			if parseErr != nil {
				return parseErr
			}
			timeout, parseErr := time.ParseDuration(value)
			if parseErr != nil || timeout <= 0 {
				return fmt.Errorf("execution.execution_timeout must be a positive duration")
			}
			e.ExecutionTimeout = &timeout
		case "max_revision_rounds":
			if node.Tag != "!!int" || node.Decode(&e.MaxRevisionRounds) != nil || e.MaxRevisionRounds <= 0 {
				return fmt.Errorf("execution.max_revision_rounds must be a positive integer")
			}
		case "options":
			e.Options, err = executionOptions(node)
		case "fallback_models":
			e.FallbackModelsSet = true
			if node.Kind != yaml.SequenceNode {
				return fmt.Errorf("fallback_models must be an ordered list")
			}
			for _, item := range node.Content {
				entryFields, parseErr := executionFields(item, "model", "options")
				if parseErr != nil {
					return parseErr
				}
				var entry FallbackModel
				if entryFields["model"] == nil {
					return fmt.Errorf("fallback model requires model")
				}
				entry.Model, parseErr = executionString(entryFields["model"])
				if parseErr != nil {
					return parseErr
				}
				if strings.TrimSpace(entry.Model) == "" {
					return fmt.Errorf("fallback model is blank")
				}
				if opt := entryFields["options"]; opt != nil {
					entry.Options, parseErr = executionOptions(opt)
					if parseErr != nil {
						return parseErr
					}
				}
				e.FallbackModels = append(e.FallbackModels, entry)
			}
		case "capacity_fallback":
			cf, parseErr := executionFields(node, "after_consecutive_failures", "after_elapsed")
			if parseErr != nil {
				return parseErr
			}
			e.CapacityFallback = &CapacityFallback{}
			if count := cf["after_consecutive_failures"]; count != nil {
				if count.Tag != "!!int" {
					return fmt.Errorf("capacity threshold must be an integer")
				}
				if err = count.Decode(&e.CapacityFallback.AfterConsecutiveFailures); err != nil {
					return err
				}
				if e.CapacityFallback.AfterConsecutiveFailures <= 0 {
					return fmt.Errorf("capacity threshold must be positive")
				}
			}
			if elapsed := cf["after_elapsed"]; elapsed != nil {
				e.CapacityFallback.AfterElapsed, err = executionString(elapsed)
				if err != nil {
					return err
				}
				duration, parseErr := time.ParseDuration(e.CapacityFallback.AfterElapsed)
				if parseErr != nil || duration <= 0 {
					return fmt.Errorf("capacity elapsed threshold must be a positive duration")
				}
			}
		default:
			var value string
			value, err = executionString(node)
			if err != nil {
				return err
			}
			if key != "model" && strings.TrimSpace(value) == "" {
				return fmt.Errorf("execution.%s must not be blank", key)
			}
			switch key {
			case "engine":
				e.Engine = value
			case "model":
				e.Model = value
				e.ModelSet = true
			case "session_affinity":
				e.SessionAffinity = value
			case "independent_of":
				e.IndependentOf = value
			case "context_transfer":
				if value != "none" && value != "run_log" {
					return fmt.Errorf("unknown context_transfer %q", value)
				}
				e.ContextTransfer = value
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func validateExecutionReferences(states map[string]State) error {
	names := make([]string, 0, len(states))
	for name := range states {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		state := states[name]
		e := state.Execution
		if e == nil {
			continue
		}
		if state.ExecutorAction == "" || state.Terminal {
			return fmt.Errorf("state %q execution requires a work state", name)
		}
		if e.MaxRevisionRounds != 0 && (len(state.Outputs) == 0 || state.ArtifactHook == nil) {
			return fmt.Errorf("state %q execution.max_revision_rounds requires declared outputs and an artifact hook", name)
		}
		if e.SessionAffinity != "" && e.IndependentOf != "" {
			return fmt.Errorf("state %q cannot combine session_affinity and independent_of", name)
		}
		for _, ref := range []string{e.SessionAffinity, e.IndependentOf} {
			if ref == "" {
				continue
			}
			anchor, ok := states[ref]
			if !ok || anchor.ExecutorAction == "" || anchor.Terminal || anchor.Execution == nil || anchor.Execution.SessionAffinity != ref {
				return fmt.Errorf("state %q references undeclared session anchor %q", name, ref)
			}
			if e.IndependentOf == name {
				return fmt.Errorf("state %q cannot be independent of itself", name)
			}
		}
	}
	return nil
}
