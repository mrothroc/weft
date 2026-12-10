package process

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// PromptSections is a versioned, ordered alternative to a legacy literal prompt.
type PromptSections struct {
	Version  int             `yaml:"version"`
	Sections []PromptSection `yaml:"sections"`
}

type PromptSection struct {
	ID        string              `yaml:"id"`
	Requires  []PromptRequirement `yaml:"requires,omitempty"`
	Text      string              `yaml:"text"`
	Otherwise string              `yaml:"otherwise,omitempty"`
}

type PromptRequirement struct {
	Scope     string   `yaml:"scope"`
	Name      string   `yaml:"name"`
	Component string   `yaml:"component,omitempty"`
	Names     []string `yaml:"names,omitempty"`
}

// PromptSupport contains invocation facts, never a union of candidate providers.
type PromptSupport struct {
	Run        []string
	Providers  map[string][]string
	Gates      map[string][]string
	BoundGates []string
}

// UnmarshalYAML refuses unknown shapes within the versioned surface. Legacy
// state fields retain their existing decoding contract.
func (p *PromptSections) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("prompt sections must be a mapping")
	}
	allowed := map[string]bool{"version": true, "sections": true}
	if err := promptKeys(n, allowed); err != nil {
		return err
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value != "sections" {
			continue
		}
		list := n.Content[i+1]
		if list.Kind != yaml.SequenceNode {
			return fmt.Errorf("prompt sections must contain a sequence")
		}
		for _, section := range list.Content {
			if err := promptKeys(section, map[string]bool{"id": true, "requires": true, "text": true, "otherwise": true}); err != nil {
				return err
			}
			for j := 0; j < len(section.Content); j += 2 {
				if section.Content[j].Value != "requires" {
					continue
				}
				reqs := section.Content[j+1]
				if reqs.Kind != yaml.SequenceNode || len(reqs.Content) == 0 {
					return fmt.Errorf("prompt requires must be a nonempty sequence")
				}
				for _, req := range reqs.Content {
					if err := promptKeys(req, map[string]bool{"scope": true, "name": true, "component": true, "names": true}); err != nil {
						return err
					}
				}
			}
		}
	}
	type plain PromptSections
	var decoded plain
	if err := n.Decode(&decoded); err != nil {
		return err
	}
	*p = PromptSections(decoded)
	return p.Validate()
}

func promptKeys(n *yaml.Node, allowed map[string]bool) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("prompt entry must be a mapping")
	}
	for i := 0; i < len(n.Content); i += 2 {
		if !allowed[n.Content[i].Value] {
			return fmt.Errorf("unknown prompt field %q", n.Content[i].Value)
		}
		key, value := n.Content[i].Value, n.Content[i+1]
		switch key {
		case "requires", "sections":
			if value.Kind != yaml.SequenceNode {
				return fmt.Errorf("prompt %s must be a sequence", key)
			}
		case "names":
			if value.Kind != yaml.SequenceNode {
				return fmt.Errorf("prompt names must be a sequence")
			}
			for _, name := range value.Content {
				if name.Kind != yaml.ScalarNode || name.Tag != "!!str" {
					return fmt.Errorf("prompt gate names must be strings")
				}
			}
		case "version":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
				return fmt.Errorf("prompt version must be an integer")
			}
		default:
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("prompt %s must be a string", key)
			}
		}
	}
	return nil
}

func (p *PromptSections) Validate() error {
	if p == nil {
		return nil
	}
	if p.Version != 1 {
		return fmt.Errorf("unsupported prompt sections version %d", p.Version)
	}
	if len(p.Sections) == 0 {
		return fmt.Errorf("prompt sections must not be empty")
	}
	seen := map[string]bool{}
	for _, s := range p.Sections {
		if strings.TrimSpace(s.ID) == "" || seen[s.ID] {
			return fmt.Errorf("blank or duplicate prompt section id %q", s.ID)
		}
		seen[s.ID] = true
		if s.Text == "" {
			return fmt.Errorf("prompt section %q has empty text", s.ID)
		}
		for _, r := range s.Requires {
			if strings.TrimSpace(r.Name) == "" {
				return fmt.Errorf("prompt section %q has blank requirement name", s.ID)
			}
			switch r.Scope {
			case "run":
				if r.Component != "" || len(r.Names) != 0 {
					return fmt.Errorf("run requirement cannot select providers or gates")
				}
			case "provider":
				if strings.TrimSpace(r.Component) == "" || len(r.Names) != 0 {
					return fmt.Errorf("provider requirement needs only a component selector")
				}
			case "gate":
				if r.Component != "" || len(r.Names) == 0 {
					return fmt.Errorf("gate requirement needs only gate names")
				}
				names := map[string]bool{}
				for _, name := range r.Names {
					if strings.TrimSpace(name) == "" || names[name] {
						return fmt.Errorf("blank or duplicate prompt gate selector %q", name)
					}
					names[name] = true
				}
			default:
				return fmt.Errorf("unknown prompt requirement scope %q", r.Scope)
			}
		}
	}
	return nil
}

// Select concatenates literal section bytes in order. Every requirement must
// hold. Gate selectors intersect the actual bindings and require all selected
// validators and at least one participating binding.
func (p *PromptSections) Select(legacy string, support PromptSupport) string {
	if p == nil {
		return legacy
	}
	var out strings.Builder
	for _, s := range p.Sections {
		enabled := true
		for _, r := range s.Requires {
			if !support.satisfies(r) {
				enabled = false
				break
			}
		}
		if enabled {
			out.WriteString(s.Text)
		} else {
			out.WriteString(s.Otherwise)
		}
	}
	return out.String()
}

func (s PromptSupport) satisfies(r PromptRequirement) bool {
	switch r.Scope {
	case "run":
		return slices.Contains(s.Run, r.Name)
	case "provider":
		return slices.Contains(s.Providers[r.Component], r.Name)
	case "gate":
		found := false
		for _, name := range r.Names {
			if !slices.Contains(s.BoundGates, name) {
				continue
			}
			found = true
			if !slices.Contains(s.Gates[name], r.Name) {
				return false
			}
		}
		return found
	default:
		return false
	}
}
