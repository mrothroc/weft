package process

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/process/embedded"
)

// FallbackProcessName is the core-owned workflow used when a caller does not
// ask for a plugin-provided process.
const FallbackProcessName = "default"

// ResolvedProcess bundles a ProcessDefinition with its pre-built StateMachine
// and the raw YAML bytes used to construct it.
type ResolvedProcess struct {
	StageOverrides coreprocess.StageOverrides
	Definition     *ProcessDefinition
	StateMachine   *StateMachine
	RawYAML        []byte // original YAML bytes (for forwarding to workers)
}

// ProcessResolver reads the active project workflow at call time. When neither
// file tier exists, it uses the immutable embedded and plugin process cache.
type ProcessResolver struct {
	cache       map[string]*ResolvedProcess
	projectRoot string
	config      resolverConfig
}

// NewProcessResolver loads all available processes (embedded fallback + plugin)
// and pre-builds a StateMachine for each. The cache is immutable after construction.
//
// If gateRegistry and/or preconditionRegistry are non-nil, every cached process
// is validated: all gate bindings must reference gates registered in the
// GateRegistry and all precondition bindings must reference preconditions
// registered in the PreconditionRegistry. Missing references cause an error
// listing ALL missing items (not just the first).
func NewProcessResolver(ctx context.Context, projectRoot string, provider PatternProvider, opts ...ResolverOption) (*ProcessResolver, error) {
	cfg := resolverConfig{}
	for _, o := range opts {
		o(&cfg)
	}

	cache := make(map[string]*ResolvedProcess)

	// Always keep the portable fallback.
	if err := cacheProcess(cache, "default", embedded.DefaultProcessYAML, "embedded fallback"); err != nil {
		return nil, err
	}

	if provider != nil {
		names, err := provider.ListPatterns(ctx)
		if err != nil {
			return nil, fmt.Errorf("list plugin processes: %w", err)
		}
		for _, name := range UniqueSortedNames(names) {
			data, err := provider.GetPattern(ctx, name)
			if err != nil {
				if errors.Is(err, ErrPatternNotFound) {
					continue
				}
				return nil, fmt.Errorf("load plugin process %q: %w", name, err)
			}
			if err := cacheProcess(cache, name, data, "plugin"); err != nil {
				return nil, err
			}
		}
	}

	// Validate gate and precondition bindings if registries are provided.
	for name, rp := range cache {
		if err := validateProcessBindings(name, rp.Definition, cfg.gateRegistry, cfg.preconditionRegistry); err != nil {
			return nil, err
		}
	}

	return &ProcessResolver{cache: cache, projectRoot: projectRoot, config: cfg}, nil
}

func cacheProcess(cache map[string]*ResolvedProcess, name string, data []byte, source string) error {
	def, err := ParseAndValidate(data, name+" ("+source+")")
	if err != nil {
		return fmt.Errorf("load process %q: %w", name, err)
	}
	cache[name] = &ResolvedProcess{
		Definition:   def,
		StateMachine: NewStateMachine(def),
		RawYAML:      data,
	}
	return nil
}

// resolverConfig holds optional configuration for NewProcessResolver.
type resolverConfig struct {
	gateRegistry         *GateRegistry
	preconditionRegistry *PreconditionRegistry
}

// ResolverOption configures a ProcessResolver during construction.
type ResolverOption func(*resolverConfig)

// WithGateRegistry sets the gate registry for load-time validation.
func WithGateRegistry(r *GateRegistry) ResolverOption {
	return func(c *resolverConfig) { c.gateRegistry = r }
}

// WithPreconditionRegistry sets the precondition registry for load-time validation.
func WithPreconditionRegistry(r *PreconditionRegistry) ResolverOption {
	return func(c *resolverConfig) { c.preconditionRegistry = r }
}

// validateProcessBindings checks that every gate binding and precondition
// binding in the process definition references a registered implementation.
// Returns nil if no registries are provided or all bindings are satisfied.
// Collects ALL missing items before returning a single error.
func validateProcessBindings(processName string, def *ProcessDefinition, gates *GateRegistry, preconditions *PreconditionRegistry) error {
	var missing []string

	if gates != nil {
		for _, gb := range def.GateBindings {
			if !gates.HasGate(processName, gb.Gate) {
				missing = append(missing, fmt.Sprintf("gate %q (binding %s->%s)", gb.Gate, gb.From, gb.To))
			}
		}
	}

	if preconditions != nil {
		for _, pb := range def.Preconditions {
			if !preconditions.HasPrecondition(processName, pb.Check) {
				missing = append(missing, fmt.Sprintf("precondition %q (binding %s->%s)", pb.Check, pb.From, pb.To))
			}
		}
	}

	if len(missing) > 0 {
		return fmt.Errorf("process %q references unregistered bindings: %s", processName, strings.Join(missing, "; "))
	}
	return nil
}

// Resolve returns the ResolvedProcess for the given name.
// A file-tier workflow is the only selectable process while present. Without a
// file, empty string defaults to the core fallback process.
// Non-empty unknown name is a hard error (fail closed).
func (r *ProcessResolver) Resolve(name string) (*ResolvedProcess, error) {
	file, err := coreprocess.LoadProjectWorkflowFile(r.projectRoot)
	if err != nil {
		return nil, err
	}
	if file != nil {
		if name != "" && name != file.Definition.Name {
			return nil, fmt.Errorf("requested process %q conflicts with active workflow file %q (process %q); omit --workflow or pass --workflow %s", name, file.Path, file.Definition.Name, file.Definition.Name)
		}
		return r.resolveProjectWorkflow(file)
	}
	if name == "" {
		name = FallbackProcessName
	}
	rp, ok := r.cache[name]
	if !ok {
		return nil, fmt.Errorf("unknown process %q (available: %s)", name, r.availableNames())
	}
	return rp, nil
}

// ActiveProjectWorkflow returns the validated active file-tier process, or nil
// when neither file exists. It never substitutes a cached provider workflow.
func (r *ProcessResolver) ActiveProjectWorkflow() (*ResolvedProcess, error) {
	file, err := coreprocess.LoadProjectWorkflowFile(r.projectRoot)
	if err != nil || file == nil {
		return nil, err
	}
	return r.resolveProjectWorkflow(file)
}

func (r *ProcessResolver) resolveProjectWorkflow(file *coreprocess.ProjectWorkflowFile) (*ResolvedProcess, error) {
	def := file.Definition
	if err := validateProcessBindings(def.Name, def, r.config.gateRegistry, r.config.preconditionRegistry); err != nil {
		return nil, err
	}
	return &ResolvedProcess{Definition: def, StateMachine: NewStateMachine(def), RawYAML: file.Data, StageOverrides: file.StageOverrides}, nil
}

// AvailableProcesses returns only the active file name when present, otherwise
// the sorted cache names. An invalid file leaves no selectable processes; Resolve
// and ActiveProjectWorkflow report the underlying error.
func (r *ProcessResolver) AvailableProcesses() []string {
	active, err := r.ActiveProjectWorkflow()
	if err != nil {
		return nil
	}
	if active != nil {
		return []string{active.Definition.Name}
	}
	names := make([]string, 0, len(r.cache))
	for name := range r.cache {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *ProcessResolver) availableNames() string {
	names := r.AvailableProcesses()
	return fmt.Sprintf("%v", names)
}
