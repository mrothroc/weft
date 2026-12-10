package process

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"path"
	"regexp"
	"strings"
)

const ArtifactPrefix = ".weft/artifacts/"
const MaxOutputArtifacts = 32

type OutputArtifact struct {
	Name      string `yaml:"name" json:"name"`
	Path      string `yaml:"path" json:"path"`
	MediaType string `yaml:"media_type,omitempty" json:"media_type,omitempty"`
}
type ArtifactHook struct {
	Version int               `yaml:"version" json:"version"`
	Handler string            `yaml:"handler" json:"handler"`
	Params  map[string]string `yaml:"params,omitempty" json:"params,omitempty"`
}

var artifactName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ValidateArtifactPath accepts canonical literal paths in the reserved namespace.
func ValidateArtifactPath(p string) error {
	if !strings.HasPrefix(p, ArtifactPrefix) || path.Clean(p) != p || strings.ContainsAny(p, "\\\x00:$~*?[]{}") {
		return fmt.Errorf("ARTIFACT_PATH_INVALID: %q", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("ARTIFACT_PATH_INVALID: %q", p)
		}
	}
	return nil
}
func ValidateArtifacts(s State) error {
	if s.Outputs == nil && s.ArtifactHook == nil {
		return nil
	}
	if len(s.Outputs) == 0 || len(s.Outputs) > MaxOutputArtifacts || s.ArtifactHook == nil || s.Terminal || s.ExecutorAction == "" {
		return fmt.Errorf("ARTIFACT_DECLARATION_INVALID: outputs and artifact_hook require a work state")
	}
	if s.ArtifactHook.Version != 1 || strings.TrimSpace(s.ArtifactHook.Handler) == "" {
		return fmt.Errorf("ARTIFACT_DECLARATION_INVALID: unsupported or empty hook")
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for _, a := range s.Outputs {
		if !artifactName.MatchString(a.Name) || names[a.Name] || paths[a.Path] {
			return fmt.Errorf("ARTIFACT_DECLARATION_INVALID: duplicate or invalid output")
		}
		if err := ValidateArtifactPath(a.Path); err != nil {
			return err
		}
		names[a.Name], paths[a.Path] = true, true
	}
	for a := range paths {
		for b := range paths {
			if strings.HasPrefix(a, b+"/") {
				return fmt.Errorf("ARTIFACT_PATH_INVALID: overlapping output paths")
			}
		}
	}
	return nil
}
func (a *OutputArtifact) UnmarshalYAML(n *yaml.Node) error {
	fields, err := executionFields(n, "name", "path", "media_type")
	if err != nil {
		return err
	}
	for _, v := range fields {
		if v.Tag != "!!str" {
			return fmt.Errorf("artifact output fields must be strings")
		}
	}
	type plain OutputArtifact
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*a = OutputArtifact(p)
	return nil
}
func (a *ArtifactHook) UnmarshalYAML(n *yaml.Node) error {
	f, err := executionFields(n, "version", "handler", "params")
	if err != nil {
		return err
	}
	if h := f["handler"]; h != nil && h.Tag != "!!str" {
		return fmt.Errorf("artifact_hook.handler must be a string")
	}
	if v := f["version"]; v != nil && v.Tag != "!!int" {
		return fmt.Errorf("artifact_hook.version must be an integer")
	}
	if p := f["params"]; p != nil {
		if p.Kind != yaml.MappingNode {
			return fmt.Errorf("artifact_hook.params must be a mapping")
		}
		keys := map[string]bool{}
		for i := 0; i < len(p.Content); i += 2 {
			k, v := p.Content[i], p.Content[i+1]
			if k.Tag != "!!str" || v.Tag != "!!str" || keys[k.Value] {
				return fmt.Errorf("artifact_hook.params must have unique string keys and values")
			}
			keys[k.Value] = true
		}
	}
	type plain ArtifactHook
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*a = ArtifactHook(p)
	return nil
}
