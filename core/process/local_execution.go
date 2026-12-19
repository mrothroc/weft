package process

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/jsonstrict"
)

const LocalExecutionPath = ".weft/execution.local.yaml"

// StageOverrides is the execution-only part of a resolved workflow. It never
// contains the source path or workflow policy.
type StageOverrides map[string]StageOverride

// StageOverride distinguishes an omitted model from an explicit empty value.
type StageOverride struct {
	Engine  *string           `json:"engine,omitempty"`
	Model   *string           `json:"model,omitempty"`
	Options map[string]string `json:"options,omitempty"`
}

func (p StageOverrides) Clone() StageOverrides {
	dst := maps.Clone(p)
	for k, v := range dst {
		if v.Engine != nil {
			e := *v.Engine
			v.Engine = &e
		}
		if v.Model != nil {
			m := *v.Model
			v.Model = &m
		}
		v.Options = maps.Clone(v.Options)
		dst[k] = v
	}
	return dst
}

// Apply builds a private copy of each affected work state. Both file and
// inline lease resolution use this check, including for programmatic callers.
func (p StageOverrides) Apply(base *ProcessDefinition) (*ProcessDefinition, error) {
	if p == nil {
		return base, nil
	}
	if base == nil || len(p) == 0 {
		return nil, errors.New("stage overrides require an inline workflow and at least one stage")
	}
	def := *base
	def.States = maps.Clone(base.States)
	for _, name := range slices.Sorted(maps.Keys(p)) {
		s, ok := def.States[name]
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("stages.%s names an unknown state", name)
		}
		if s.Terminal || s.ExecutorAction == "" {
			return nil, fmt.Errorf("stages.%s requires a work state", name)
		}
		v := p[name]
		if v.Engine == nil && v.Model == nil && len(v.Options) == 0 {
			return nil, fmt.Errorf("stages.%s has no settings", name)
		}
		var e ExecutionSettings
		if s.Execution != nil {
			e = *s.Execution
			e.Options = maps.Clone(e.Options)
		}
		if v.Engine != nil {
			if strings.TrimSpace(*v.Engine) == "" {
				return nil, fmt.Errorf("stages.%s.engine must not be blank", name)
			}
			e.Engine = *v.Engine
		}
		if v.Model != nil {
			e.Model = *v.Model
			e.ModelSet = true
		}
		for key, value := range v.Options {
			if strings.TrimSpace(key) == "" {
				return nil, fmt.Errorf("stages.%s.options has blank key", name)
			}
			if e.Options == nil {
				e.Options = map[string]string{}
			}
			e.Options[key] = value
		}
		s.Execution = &e
		def.States[name] = s
	}
	if err := validateExecutionReferences(def.States); err != nil {
		return nil, err
	}
	return &def, nil
}

// DecodeJSON checks the complete execution extension before projection.
func (p *StageOverrides) DecodeJSON(raw []byte) error {
	var w StageOverrides
	if err := jsonstrict.Decode(raw, &w); err != nil {
		return err
	}
	if len(w) == 0 {
		return errors.New("empty stage_overrides")
	}
	var nodes map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &nodes); err != nil {
		return err
	}
	for name, fields := range nodes {
		for k, v := range fields {
			if string(v) == "null" {
				return fmt.Errorf("stage_overrides.%s.%s cannot be null", name, k)
			}
			if k == "options" {
				var opts map[string]*string
				if err := json.Unmarshal(v, &opts); err != nil {
					return err
				}
				for key, o := range opts {
					if o == nil {
						return fmt.Errorf("null option %q", key)
					}
				}
			}
		}
	}
	*p = w
	return nil
}

func localExecution(root string, file *ProjectWorkflowFile) (*ProjectWorkflowFile, error) {
	path := filepath.Join(root, LocalExecutionPath)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		return nil, newProjectWorkflowFileError(path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, newProjectWorkflowFileError(path, errors.New("expected a regular local execution file"))
	}
	if file == nil {
		return nil, newProjectWorkflowFileError(path, errors.New("remove local execution overrides or create a project workflow"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, newProjectWorkflowFileError(path, err)
	}
	patch, line, err := parseLocalExecution(data, file.Definition)
	if err != nil {
		problem := newProjectWorkflowFileError(path, err)
		if line > 0 {
			problem.Line = line
		}
		return nil, problem
	}
	file.Definition, err = patch.Apply(file.Definition)
	if err != nil {
		return nil, newProjectWorkflowFileError(path, err)
	}
	file.StageOverrides = patch
	return file, nil
}

func plainLocalNode(n *yaml.Node) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 || n.Tag == "!!merge" {
		return fmt.Errorf("unsupported YAML feature at line %d", n.Line)
	}
	for _, child := range n.Content {
		if err := plainLocalNode(child); err != nil {
			return err
		}
	}
	return nil
}

func parseLocalExecution(data []byte, base *ProcessDefinition) (StageOverrides, int, error) {
	d := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := d.Decode(&doc); err != nil && err != io.EOF {
		return nil, 0, &YAMLSyntaxError{Err: err}
	}
	if len(doc.Content) != 1 || doc.Content[0] == nil || doc.Content[0].Kind != yaml.MappingNode {
		return nil, 1, errors.New("expected nonempty stages mapping")
	}
	root := doc.Content[0]
	if err := d.Decode(&yaml.Node{}); err != io.EOF {
		if err != nil {
			return nil, 0, &YAMLSyntaxError{Err: err}
		}
		return nil, 0, errors.New("expected one local execution document")
	}
	if err := plainLocalNode(&doc); err != nil {
		return nil, 0, err
	}
	top, err := executionFields(root, "stages")
	if err != nil {
		return nil, root.Line, err
	}
	stages := top["stages"]
	if stages == nil || stages.Kind != yaml.MappingNode || len(stages.Content) == 0 {
		return nil, 1, errors.New("expected nonempty stages mapping")
	}
	p := StageOverrides{}
	for i := 0; i < len(stages.Content); i += 2 {
		key, n := stages.Content[i], stages.Content[i+1]
		name, err := executionString(key)
		if err != nil {
			return nil, key.Line, err
		}
		if _, ok := p[name]; ok {
			return nil, key.Line, fmt.Errorf("duplicate stage %q", name)
		}
		if _, ok := base.States[name]; !ok {
			return nil, key.Line, fmt.Errorf("stages.%s names an unknown state", name)
		}
		if n.Kind == yaml.MappingNode {
			for j := 0; j < len(n.Content); j += 2 {
				field := n.Content[j]
				switch field.Value {
				case "engine", "model", "options":
				default:
					return nil, field.Line, fmt.Errorf("stages.%s.%s is not allowed", name, field.Value)
				}
			}
		}
		var e ExecutionSettings
		if err := e.UnmarshalYAML(n); err != nil {
			return nil, n.Line, fmt.Errorf("stages.%s: %w", name, err)
		}
		v := StageOverride{}
		if len(e.Options) > 0 {
			v.Options = e.Options
		}
		if e.Engine != "" {
			v.Engine = &e.Engine
		}
		if e.ModelSet {
			v.Model = &e.Model
		}
		p[name] = v
	}
	return p, 0, nil
}
