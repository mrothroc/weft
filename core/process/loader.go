package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/process/embedded"
)

// ErrPatternNotFound is returned when a pattern provider does not have
// the requested process definition.
var ErrPatternNotFound = errors.New("pattern not found")

// ErrProviderAdvertisedNotServed is returned when a process provider lists a
// process as available but then reports that same process as not found.
var ErrProviderAdvertisedNotServed = errors.New("the active process provider advertises this process but did not serve it")

// ProcessProvider is an interface for retrieving process definition YAML
// by name. The plugin.ComponentRouter implements this via an adapter,
// allowing the process loader to query plugins without importing the
// plugin package (avoiding import cycles).
type ProcessProvider interface {
	// GetPattern returns the raw YAML bytes for the named process definition.
	// Returns ErrPatternNotFound if the provider does not have it.
	GetPattern(ctx context.Context, name string) ([]byte, error)

	// ListPatterns returns the process definitions available from this provider.
	ListPatterns(ctx context.Context) ([]string, error)
}

// PatternProvider is kept as an alias for backward compatibility.
type PatternProvider = ProcessProvider

// mapPatternProvider implements ProcessProvider backed by a static map.
type mapPatternProvider struct {
	processes map[string][]byte
}

func (m *mapPatternProvider) GetPattern(_ context.Context, name string) ([]byte, error) {
	data, ok := m.processes[name]
	if !ok {
		return nil, ErrPatternNotFound
	}
	return data, nil
}

func (m *mapPatternProvider) ListPatterns(_ context.Context) ([]string, error) {
	names := make([]string, 0, len(m.processes))
	for name := range m.processes {
		names = append(names, name)
	}
	return names, nil
}

// NewProcessProviderFromMap creates a ProcessProvider backed by a static
// map of process name to YAML bytes. Useful for tests and bundled plugins.
func NewProcessProviderFromMap(processes map[string][]byte) ProcessProvider {
	return &mapPatternProvider{processes: processes}
}

// NewPatternProviderFromMap is kept for backward compatibility.
func NewPatternProviderFromMap(processes map[string][]byte) PatternProvider {
	return NewProcessProviderFromMap(processes)
}

// Load loads a ProcessDefinition. It is the backward-compatible entry point:
// it delegates to LoadWithProvider with a nil provider, so it runs the same
// 4-tier resolution documented there with the provider tier necessarily empty:
//  1. .weft/process.yaml — custom process file (highest priority)
//  2. .weft/workflows/default.yaml — user-editable workflow file
//  3. ProcessProvider — skipped here; the provider is nil
//  4. Built-in "default" process (lowest priority)
//
// It validates the definition before returning it.
func Load(ctx context.Context, projectRoot, configProcessName string) (*ProcessDefinition, error) {
	return LoadWithProvider(ctx, projectRoot, configProcessName, nil)
}

// ParseAndValidate parses raw YAML into a ProcessDefinition and validates
// its structural invariants. The source parameter identifies the origin for
// error messages. It is the canonical parse+validate step used by the loader
// tiers and by provider-cache layers that load process YAML directly.
func ParseAndValidate(data []byte, source string) (*ProcessDefinition, error) {
	def, err := ParseProcessYAML(data)
	if err != nil {
		return nil, fmt.Errorf("load process %q: %w", source, err)
	}
	if err := validate(def); err != nil {
		return nil, fmt.Errorf("load process %q: %w", source, err)
	}
	return def, nil
}

// LoadOptions carries optional behavior knobs for LoadWithOptions. The zero
// value is the legacy LoadWithProvider behavior.
type LoadOptions struct {
	// IgnoreLocalExecution prevents a name-only lease from inheriting the
	// worker checkout's preferences after dispatch.
	IgnoreLocalExecution bool
	// Disabled is retained for callers that construct a filtered ProcessProvider
	// before calling LoadWithOptions. Disabled owners should contribute no
	// workflows to that provider; the loader only reads the provider it is
	// explicitly passed.
	Disabled map[string]struct{}
}

// LoadWithProvider loads a ProcessDefinition using 4-tier resolution:
//  1. .weft/process.yaml — custom process file (highest priority)
//  2. .weft/workflows/default.yaml — user-visible/editable workflow file
//  3. ProcessProvider — configProcessName resolved by the explicit provider
//  4. Built-in "default" process (lowest priority fallback)
//
// It validates the definition before returning it.
//
// Equivalent to LoadWithOptions(ctx, projectRoot, configProcessName, provider, LoadOptions{}).
func LoadWithProvider(ctx context.Context, projectRoot, configProcessName string, provider ProcessProvider) (*ProcessDefinition, error) {
	return LoadWithOptions(ctx, projectRoot, configProcessName, provider, LoadOptions{})
}

// ProjectWorkflowFile is the validated active file from the project workflow tiers.
// Data preserves the file bytes, including comments and formatting.
// Definition includes local choices, which StageOverrides records separately.
type ProjectWorkflowFile struct {
	StageOverrides StageOverrides
	Path           string
	Tier           int
	Data           []byte
	Definition     *ProcessDefinition
}

// LoadProjectWorkflowFile reads .weft/process.yaml (tier 1), then
// .weft/workflows/default.yaml (tier 2). Local execution settings require a base file.
// An unreadable or invalid higher-priority file fails closed; tier 1 additionally
// rejects non-empty gate bodies because implementations belong to plugins.
func LoadProjectWorkflowFile(projectRoot string) (*ProjectWorkflowFile, error) {
	file, err := projectWorkflowSource(projectRoot)
	if err != nil {
		return nil, err
	}
	return localExecution(projectRoot, file)
}

func projectWorkflowSource(projectRoot string) (*ProjectWorkflowFile, error) {
	paths := []string{
		filepath.Join(projectRoot, ".weft", "process.yaml"),
		filepath.Join(projectRoot, ".weft", "workflows", "default.yaml"),
	}
	for i, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, newProjectWorkflowFileError(path, err)
		}
		def, err := ParseProcessYAML(data)
		if err == nil {
			err = validate(def)
		}
		if err != nil {
			return nil, newProjectWorkflowFileError(path, err)
		}
		if i == 0 {
			if err := unsupportedProjectGateBody(data); err != nil {
				return nil, newProjectWorkflowFileError(path, err)
			}
		}
		return &ProjectWorkflowFile{Path: path, Tier: i + 1, Data: data, Definition: def}, nil
	}
	return nil, nil
}

// LoadWithOptions is the options-bearing variant of LoadWithProvider. The only
// embedded fallback is the core-owned "default" workflow; non-default workflows
// resolve through the explicit provider.
func LoadWithOptions(ctx context.Context, projectRoot, configProcessName string, provider ProcessProvider, opts LoadOptions) (*ProcessDefinition, error) {
	load := LoadProjectWorkflowFile
	if opts.IgnoreLocalExecution {
		load = projectWorkflowSource
	}
	file, err := load(projectRoot)
	if err != nil {
		return nil, err
	}
	if file != nil {
		slog.Info("loaded process definition from disk", "source", file.Path)
		return file.Definition, nil
	}

	// Determine which process name to resolve.
	// Treat "true"/"false" as empty — these are boolean-as-string config
	// artifacts from older versions where "process" was a boolean toggle.
	resolvedName := configProcessName
	if resolvedName == "" || resolvedName == "true" || resolvedName == "false" {
		resolvedName = "default"
	}

	// Tier 3: Query the plugin provider for the pattern.
	if provider != nil {
		pluginData, pluginErr := provider.GetPattern(ctx, resolvedName)
		if pluginErr == nil {
			return ParseAndValidate(pluginData, resolvedName+" (plugin)")
		}
		// If not found in the plugin, fall through to builtins.
		if !errors.Is(pluginErr, ErrPatternNotFound) {
			return nil, fmt.Errorf("load process %q (plugin): %w", resolvedName, pluginErr)
		}
	}

	// Tier 4: Only the minimal default remains embedded in core as a fail-safe.
	if resolvedName == "default" {
		slog.Info("loaded process definition from embedded", "name", resolvedName)
		return ParseAndValidate(embedded.DefaultProcessYAML, resolvedName)
	}

	names := []string{"default"}
	if provider != nil {
		providerNames, listErr := provider.ListPatterns(ctx)
		if listErr != nil {
			return nil, fmt.Errorf("list plugin processes: %w", listErr)
		}
		names = append(names, providerNames...)
	}
	names = UniqueSortedNames(names)
	available := strings.Join(names, ", ")
	if slices.Contains(names, resolvedName) {
		return nil, fmt.Errorf("load process %q: %w (advertised: %s); the provider's advertised list and its lookup disagree", resolvedName, ErrProviderAdvertisedNotServed, available)
	}
	return nil, fmt.Errorf("load process %q: unknown bundled process (available: %s)", resolvedName, available)
}

// RejectUnsupportedProjectGateBodies prevents .weft/process.yaml from
// silently accepting declarative gate implementations that the runtime does
// not execute. Gate implementations are supplied by the active plugin; a
// custom process may declare a gate name with an empty mapping and bind it to a
// transition, but deterministic/stochastic/script/scoring keys are not runtime
// configuration today.
func RejectUnsupportedProjectGateBodies(data []byte, source string) error {
	if err := unsupportedProjectGateBody(data); err != nil {
		return fmt.Errorf("load process %q: %w", source, err)
	}
	return nil
}

func unsupportedProjectGateBody(data []byte) error {
	var raw struct {
		Gates map[string]map[string]any `yaml:"gates"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		// ParseAndValidate already reports syntax/type errors with richer context.
		return nil
	}
	offendingNames := make([]string, 0, len(raw.Gates))
	for name, body := range raw.Gates {
		if len(body) > 0 {
			offendingNames = append(offendingNames, name)
		}
	}
	if len(offendingNames) == 0 {
		return nil
	}
	slices.Sort(offendingNames)
	name := offendingNames[0]
	body := raw.Gates[name]
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return fmt.Errorf("gate %q contains unsupported declarative configuration (%s); gate implementations are plugin-owned, so declare it as %q and bind that runtime gate name instead",
		name, strings.Join(keys, ", "), name+": {}")
}

// UniqueSortedNames returns the input names sorted ascending with duplicates
// and empty strings removed. It is the canonical normalization applied to
// aggregated ListPatterns results.
func UniqueSortedNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	if len(out) < 2 {
		return out
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// validate checks structural invariants of a ProcessDefinition:
//   - All transition from/to states reference declared states
//   - Gate binding gate names reference declared gates
//   - No orphan states unreachable from initial
//   - At least one terminal state exists
//   - Gate dimension weights sum to approximately 1.0 (tolerance 0.01)
func validate(def *ProcessDefinition) error {
	var errs []string

	// Check initial state is declared.
	if def.Initial == "" {
		errs = append(errs, "initial state is empty")
	} else if _, ok := def.States[def.Initial]; !ok {
		errs = append(errs, fmt.Sprintf("initial state %q is not declared", def.Initial))
	}

	// 1. All transition from/to reference declared states.
	for from, tos := range def.Transitions {
		if _, ok := def.States[from]; !ok {
			errs = append(errs, fmt.Sprintf("transition from undeclared state %q", from))
		}
		for _, to := range tos {
			if _, ok := def.States[to]; !ok {
				errs = append(errs, fmt.Sprintf("transition to undeclared state %q (from %q)", to, from))
			}
		}
	}

	// Check universal transitions reference declared states.
	for _, u := range def.Universal {
		if _, ok := def.States[u]; !ok {
			errs = append(errs, fmt.Sprintf("universal transition to undeclared state %q", u))
		}
	}

	// 2. Gate binding gate names reference declared gates and valid transitions.
	for _, gb := range def.GateBindings {
		if _, ok := def.Gates[gb.Gate]; !ok {
			errs = append(errs, fmt.Sprintf("gate binding references undeclared gate %q (transition %q -> %q)", gb.Gate, gb.From, gb.To))
		}
		if _, ok := def.States[gb.From]; !ok {
			errs = append(errs, fmt.Sprintf("gate binding references undeclared state %q (from)", gb.From))
		}
		if _, ok := def.States[gb.To]; !ok {
			errs = append(errs, fmt.Sprintf("gate binding references undeclared state %q (to)", gb.To))
		}
		// Verify the gate binding references a defined transition.
		found := false
		for _, to := range def.Transitions[gb.From] {
			if to == gb.To {
				found = true
				break
			}
		}
		if !found {
			for _, u := range def.Universal {
				if u == gb.To {
					found = true
					break
				}
			}
		}
		if !found {
			errs = append(errs, fmt.Sprintf("gate binding references undefined transition %q -> %q", gb.From, gb.To))
		}
	}

	// 3. At least one terminal state.
	hasTerminal := false
	for _, s := range def.States {
		if s.Terminal {
			hasTerminal = true
			break
		}
	}
	if !hasTerminal {
		errs = append(errs, "no terminal state declared")
	}

	// 4. No orphan states: every state must be reachable from initial.
	if def.Initial != "" {
		reachable := reachableStates(def)
		for name := range def.States {
			if !reachable[name] {
				errs = append(errs, fmt.Sprintf("orphan state %q is not reachable from initial state %q", name, def.Initial))
			}
		}
	}

	// 5. Gate dimension weights sum to ~1.0. Thresholds are either normalized
	// score thresholds [0.0, 1.0] or small integer severity-count caps [1, 10].
	for gateName, gc := range def.Gates {
		if !validGateThreshold(gc.Threshold) {
			errs = append(errs, fmt.Sprintf("gate %q threshold %.4f out of range [0.0, 1.0] or count cap [1, 10]", gateName, gc.Threshold))
		}
		if len(gc.Dimensions) == 0 {
			continue
		}
		sum := 0.0
		for dimName, w := range gc.Dimensions {
			if w < 0 {
				errs = append(errs, fmt.Sprintf("gate %q dimension %q has negative weight %.4f", gateName, dimName, w))
			}
			sum += w
		}
		if math.Abs(sum-1.0) > 0.01 {
			errs = append(errs, fmt.Sprintf("gate %q dimensions sum to %.4f, expected ~1.0", gateName, sum))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("validation failed: %s", strings.Join(errs, "; "))
	}
	return nil
}

func validGateThreshold(threshold float64) bool {
	if threshold >= 0.0 && threshold <= 1.0 {
		return true
	}
	return threshold >= 1.0 && threshold <= 10.0 && math.Trunc(threshold) == threshold
}

// reachableStates returns the set of state names reachable from the initial state
// via BFS over transitions and universal transitions.
func reachableStates(def *ProcessDefinition) map[string]bool {
	visited := make(map[string]bool)
	queue := make([]string, 1, 1+len(def.Universal))
	queue[0] = def.Initial
	visited[def.Initial] = true

	// Seed universal transition targets — reachable from any state.
	for _, u := range def.Universal {
		if !visited[u] {
			visited[u] = true
			queue = append(queue, u)
		}
	}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		// Follow explicit transitions from current state.
		for _, to := range def.Transitions[current] {
			if !visited[to] {
				visited[to] = true
				queue = append(queue, to)
			}
		}
	}

	return visited
}
