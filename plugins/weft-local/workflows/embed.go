package workflows

import (
	"embed"
	"fmt"

	"wefthq.dev/weft/core/process"
	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/schemas"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// localFS holds workflow YAMLs that belong to weft-local but are NOT part of
// the cross-plugin SDLC contract. Today this is just simple-pipeline (a small
// non-SDLC pipeline used by tests and demos). Canonical SDLC lifecycles
// (software-engineering, design-lifecycle, release-lifecycle, escalation-
// lifecycle) come from sdlccontract; v7 P1a moved those out of this package.
//
//go:embed simple-pipeline.yaml
var localFS embed.FS

// localWorkflowPaths lists the local-only YAML files (not in sdlc-contract).
var localWorkflowPaths = map[string]string{
	"simple-pipeline": "simple-pipeline.yaml",
}

// contractWorkflowNames derives the lifecycle-name catalog from the
// authoritative sdlc-contract publisher. Never hand-maintain canonical
// lifecycle names here: adding a lifecycle to sdlc-contract automatically
// flows into Read and Bundled. The lifecycleSchemaBindings coverage test in
// embed_test.go then fails until a validation binding is added, which is the
// intended drift alarm. Local-only workflow names remain explicit in
// localWorkflowPaths and are appended explicitly by Bundled.
var contractWorkflowNames = sdlccontract.Names()

// Read returns the raw YAML for a bundled workflow owned by the weft-local
// plugin or re-exported from sdlc-contract. SDLC lifecycle names route to
// sdlc-contract; local-only names (today: simple-pipeline) route to localFS.
func Read(name string) ([]byte, error) {
	if path, ok := localWorkflowPaths[name]; ok {
		return localFS.ReadFile(path)
	}
	for _, contractName := range contractWorkflowNames {
		if name == contractName {
			return sdlccontract.Read(name)
		}
	}
	return nil, fmt.Errorf("unknown bundled workflow %q", name)
}

// MustRead returns the raw YAML for a bundled workflow and panics on error.
func MustRead(name string) []byte {
	data, err := Read(name)
	if err != nil {
		panic(fmt.Sprintf("read weft-local workflow %q: %v", name, err))
	}
	return data
}

// Bundled returns every workflow YAML owned or re-exported by the weft-local
// plugin: local-only (simple-pipeline) plus the four canonical SDLC
// lifecycles from sdlc-contract.
func Bundled() (map[string][]byte, error) {
	out := make(map[string][]byte, len(localWorkflowPaths)+len(contractWorkflowNames))
	for name := range localWorkflowPaths {
		data, err := Read(name)
		if err != nil {
			return nil, err
		}
		out[name] = data
	}
	for _, name := range contractWorkflowNames {
		data, err := Read(name)
		if err != nil {
			return nil, err
		}
		out[name] = data
	}
	return out, nil
}

// workflowSchemaBinding pairs a bundled lifecycle workflow with the
// authoritative set of statuses its states must validate against.
//
// statusSource is a thin provider so a single binding list can span two
// kinds of authority:
//
//   - release-lifecycle / design-lifecycle validate against the PUBLIC tool
//     JSON schema (schemas.StatusEnums) — those entities expose their full
//     status set on the public surface.
//   - software-engineering / escalation-lifecycle validate against the
//     GENERATED PLUGIN MODEL status set (weftlocalmodel.*Statuses). The
//     public tasks.json intentionally omits internal task states, so the
//     model — generated from the lifecycle YAML — is the correct authority
//     for these two.
type workflowSchemaBinding struct {
	workflowName           string
	entityName             string
	statusSource           func() ([]string, error)
	deprecatedSchemaStates []string
}

// schemaStatusSource returns a statusSource backed by a public tool JSON
// schema (schemas.StatusEnums).
func schemaStatusSource(schemaName string) func() ([]string, error) {
	return func() ([]string, error) {
		return schemas.StatusEnums(schemaName)
	}
}

// lifecycleSchemaBindings declares exactly one validation binding per
// canonical SDLC lifecycle published by sdlc-contract. The binding-coverage
// test asserts this stays in lockstep with sdlccontract.Names().
var lifecycleSchemaBindings = []workflowSchemaBinding{
	{
		workflowName: "release-lifecycle",
		entityName:   "release status",
		statusSource: schemaStatusSource("releases"),
	},
	{
		workflowName: "design-lifecycle",
		entityName:   "design status",
		statusSource: schemaStatusSource("designs"),
	},
	{
		workflowName: "software-engineering",
		entityName:   "task status",
		// Generated plugin-model task statuses, NOT public tasks.json
		// (which omits internal states).
		statusSource: func() ([]string, error) {
			return weftlocalmodel.TaskStatuses(), nil
		},
	},
	{
		workflowName: "escalation-lifecycle",
		entityName:   "escalation status",
		// Generated plugin-model escalation statuses.
		statusSource: func() ([]string, error) {
			return weftlocalmodel.EscalationStatuses(), nil
		},
	},
}

// ValidateBundledWorkflows loads every bundled lifecycle workflow and
// validates each against its canonical status set. Call once at plugin
// process startup; it has no import-time side effects.
func ValidateBundledWorkflows() error {
	workflows, err := Bundled()
	if err != nil {
		return fmt.Errorf("load bundled workflows: %w", err)
	}
	return validateLifecycleWorkflowMap(workflows)
}

func validateLifecycleWorkflowMap(workflows map[string][]byte) error {
	for _, binding := range lifecycleSchemaBindings {
		data, ok := workflows[binding.workflowName]
		if !ok {
			return fmt.Errorf("missing bundled workflow %q", binding.workflowName)
		}

		def, err := process.ParseProcessYAML(data)
		if err != nil {
			return fmt.Errorf("parse workflow %q: %w", binding.workflowName, err)
		}

		schemaStates, err := binding.statusSource()
		if err != nil {
			return fmt.Errorf("load canonical states for workflow %q: %w", binding.workflowName, err)
		}

		if err := process.ValidateAgainstSchema(def, schemaStates, binding.entityName, process.SchemaValidationOptions{
			DeprecatedSchemaStates: binding.deprecatedSchemaStates,
		}); err != nil {
			return err
		}
	}
	return nil
}
