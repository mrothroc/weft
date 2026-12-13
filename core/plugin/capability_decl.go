package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Keep the normal decoder for legacy fields. The opt-in must be unambiguous:
// YAML accepts "yes" for a Go bool and JSON folds keys and takes the last value.
type plainCapability CapabilityDecl

func (d *CapabilityDecl) UnmarshalYAML(node *yaml.Node) error {
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return err
	}
	for key, value := range fields {
		if !strings.EqualFold(key, "composable") {
			continue
		}
		if key != "composable" || (value.ShortTag() != "!!bool" && value.ShortTag() != "!!null") {
			return fmt.Errorf("composable must be a boolean or null with exact field spelling")
		}
	}
	var decoded plainCapability
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*d = CapabilityDecl(decoded)
	return nil
}

func (d *CapabilityDecl) UnmarshalJSON(raw []byte) error {
	var decoded plainCapability
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return err
	}
	seen := false
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := token.(string)
		if strings.EqualFold(key, "composable") {
			if key != "composable" || seen {
				return fmt.Errorf("duplicate or incorrectly spelled composable field")
			}
			seen = true
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
	}
	*d = CapabilityDecl(decoded)
	return nil
}
