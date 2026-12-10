package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var componentNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// ComponentMap holds component declarations in manifest declaration order.
type ComponentMap struct {
	names      []string
	components map[string]*Component
}

// NewComponentMap constructs a ComponentMap from programmatic data.
// Names are sorted for deterministic test and fixture setup. Empty names are
// ignored; non-empty names are accepted without wire-format validation.
func NewComponentMap(m map[string]*Component) ComponentMap {
	if len(m) == 0 {
		return ComponentMap{}
	}
	names := make([]string, 0, len(m))
	for name := range m {
		if name == "" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	cm := ComponentMap{
		names:      make([]string, 0, len(names)),
		components: make(map[string]*Component, len(names)),
	}
	for _, name := range names {
		cm.names = append(cm.names, name)
		cm.components[name] = m[name]
	}
	return cm
}

// Get returns the named component, or nil when it is absent.
func (cm ComponentMap) Get(name string) *Component {
	if cm.components == nil {
		return nil
	}
	return cm.components[name]
}

// Set stores, replaces, or deletes a component declaration.
func (cm *ComponentMap) Set(name string, c *Component) {
	if name == "" {
		return
	}
	if c == nil {
		cm.delete(name)
		return
	}
	if cm.components == nil {
		cm.components = make(map[string]*Component)
	}
	if _, exists := cm.components[name]; !exists {
		cm.names = append(cm.names, name)
	}
	cm.components[name] = c
}

// Names returns declared component names in declaration order.
func (cm ComponentMap) Names() []string {
	if len(cm.names) == 0 {
		return nil
	}
	out := make([]string, len(cm.names))
	copy(out, cm.names)
	return out
}

// EnabledNames returns enabled component names in declaration order.
func (cm ComponentMap) EnabledNames() []string {
	var out []string
	for _, name := range cm.names {
		c := cm.components[name]
		if c != nil && c.Enabled {
			out = append(out, name)
		}
	}
	return out
}

// HasAny returns true if at least one component is declared.
func (cm ComponentMap) HasAny() bool {
	return cm.Len() > 0
}

// AllComponents returns component declarations in declaration order.
func (cm ComponentMap) AllComponents() []*Component {
	if len(cm.names) == 0 {
		return nil
	}
	out := make([]*Component, 0, len(cm.names))
	for _, name := range cm.names {
		if c, ok := cm.components[name]; ok {
			out = append(out, c)
		}
	}
	return out
}

// AllNamedComponents returns a copy of the backing component map.
func (cm ComponentMap) AllNamedComponents() map[string]*Component {
	out := make(map[string]*Component, cm.Len())
	for _, name := range cm.names {
		if c, ok := cm.components[name]; ok {
			out[name] = c
		}
	}
	return out
}

// Len returns the number of declared components.
func (cm ComponentMap) Len() int {
	if len(cm.names) == 0 || cm.components == nil {
		return 0
	}
	n := 0
	for _, name := range cm.names {
		if _, ok := cm.components[name]; ok {
			n++
		}
	}
	return n
}

// UnmarshalYAML decodes a component map while preserving source key order.
func (cm *ComponentMap) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || isYAMLNull(value) {
		*cm = ComponentMap{}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("components must be a mapping of component names to component objects (e.g. gates: {enabled: true}), not a %s; the legacy array form is no longer supported", yamlKind(value.Kind))
	}

	out := ComponentMap{
		names:      make([]string, 0, len(value.Content)/2),
		components: make(map[string]*Component, len(value.Content)/2),
	}
	seen := make(map[string]struct{}, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		name := value.Content[i].Value
		if err := validateWireComponentName(name); err != nil {
			return err
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("duplicate component %q", name)
		}
		seen[name] = struct{}{}

		var c *Component
		if err := decodeYAMLComponent(value.Content[i+1], &c); err != nil {
			return fmt.Errorf("components[%q]: %w", name, err)
		}
		out.names = append(out.names, name)
		out.components[name] = c
	}
	*cm = out
	return nil
}

// Decode the effective YAML fields once for the strict opt-in check. This
// also handles YAML aliases and merges through the existing YAML decoder.
func decodeYAMLComponent(node *yaml.Node, c **Component) error {
	if !isYAMLNull(node) {
		var fields map[string]yaml.Node
		if err := node.Decode(&fields); err != nil {
			return err
		}
		if value, present := fields["protocol_only"]; present {
			for value.Kind == yaml.AliasNode && value.Alias != nil {
				value = *value.Alias
			}
			if value.ShortTag() != "!!bool" {
				return fmt.Errorf("protocol_only must be a boolean")
			}
		}
	}
	return node.Decode(c)
}

// MarshalYAML encodes a component map in declaration order.
func (cm ComponentMap) MarshalYAML() (interface{}, error) {
	node := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
	}
	for _, name := range cm.names {
		c, ok := cm.components[name]
		if !ok {
			continue
		}
		key := &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!str",
			Value: name,
		}
		var value yaml.Node
		if err := value.Encode(c); err != nil {
			return nil, fmt.Errorf("components[%q]: %w", name, err)
		}
		node.Content = append(node.Content, key, &value)
	}
	return node, nil
}

// UnmarshalJSON decodes a structured component object.
func (cm *ComponentMap) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("components must be a JSON object: empty input")
	}
	if bytes.Equal(trimmed, []byte("null")) {
		*cm = ComponentMap{}
		return nil
	}

	switch trimmed[0] {
	case '{':
		return cm.unmarshalJSONObject(trimmed)
	case '[':
		return fmt.Errorf(`components must be a JSON object mapping component names to component objects (e.g. {"gates": {"enabled": true}}), not an array; the legacy array form is no longer supported`)
	default:
		return fmt.Errorf(`components must be a JSON object mapping component names to component objects (e.g. {"gates": {"enabled": true}}): %s`, trimmed)
	}
}

// MarshalJSON encodes a component map as a JSON object in declaration order.
func (cm ComponentMap) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	wrote := false
	for _, name := range cm.names {
		c, ok := cm.components[name]
		if !ok {
			continue
		}
		encoded, err := json.Marshal(c)
		if err != nil {
			return nil, fmt.Errorf("components[%q]: %w", name, err)
		}
		if wrote {
			buf.WriteByte(',')
		}
		buf.WriteString(strconv.Quote(name))
		buf.WriteByte(':')
		buf.Write(encoded)
		wrote = true
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func (cm *ComponentMap) unmarshalJSONObject(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("components must be a JSON object: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("components must be a JSON object: %s", data)
	}

	out := ComponentMap{
		names:      []string{},
		components: map[string]*Component{},
	}
	seen := map[string]struct{}{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("components object key: %w", err)
		}
		name, ok := tok.(string)
		if !ok {
			return fmt.Errorf("components object key must be a string")
		}
		if err := validateWireComponentName(name); err != nil {
			return err
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("duplicate component %q", name)
		}
		seen[name] = struct{}{}

		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("components[%q]: %w", name, err)
		}
		var c *Component
		if err := decodeJSONComponent(raw, &c); err != nil {
			return fmt.Errorf("components[%q]: %w", name, err)
		}
		out.names = append(out.names, name)
		out.components[name] = c
	}
	if tok, err := dec.Token(); err != nil {
		return fmt.Errorf("components object: %w", err)
	} else if delim, ok := tok.(json.Delim); !ok || delim != '}' {
		return fmt.Errorf("components object: expected closing object delimiter")
	}
	if err := ensureJSONEOF(dec); err != nil {
		return err
	}
	*cm = out
	return nil
}

func decodeJSONComponent(raw json.RawMessage, c **Component) error {
	// The normal decoder owns component shape and other field types. Its
	// bool handling accepts null and duplicate members, so check the marker
	// against the original tokens before accepting the declaration.
	if err := json.Unmarshal(raw, c); err != nil || *c == nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return err
	}
	seen := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		name, _ := key.(string)
		if !strings.EqualFold(name, "protocol_only") {
			continue
		}
		if seen {
			return fmt.Errorf("duplicate protocol_only field")
		}
		if name != "protocol_only" || !bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false")) {
			return fmt.Errorf("protocol_only must be declared as a boolean")
		}
		seen = true
	}
	return nil
}

func (cm *ComponentMap) delete(name string) {
	if cm.components == nil {
		return
	}
	if _, exists := cm.components[name]; !exists {
		return
	}
	delete(cm.components, name)
	for i, existing := range cm.names {
		if existing == name {
			cm.names = append(cm.names[:i], cm.names[i+1:]...)
			break
		}
	}
	if len(cm.components) == 0 {
		cm.components = nil
		cm.names = nil
	}
}

func validateWireComponentName(name string) error {
	if !componentNamePattern.MatchString(name) {
		return fmt.Errorf("component name %q must match pattern ^[a-z][a-z0-9_-]*$", name)
	}
	return nil
}

func isYAMLNull(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && (node.Tag == "!!null" || node.Value == "")
}

func yamlKind(kind yaml.Kind) string {
	switch kind {
	case yaml.DocumentNode:
		return "document"
	case yaml.SequenceNode:
		return "sequence"
	case yaml.MappingNode:
		return "mapping"
	case yaml.ScalarNode:
		return "scalar"
	case yaml.AliasNode:
		return "alias"
	default:
		return fmt.Sprintf("kind %d", kind)
	}
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra json.RawMessage
	if err := dec.Decode(&extra); err == nil {
		return fmt.Errorf("components must contain a single JSON value")
	} else if err != io.EOF {
		return fmt.Errorf("components trailing data: %w", err)
	}
	return nil
}
