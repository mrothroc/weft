// Package skillmetadata derives first-party manifest descriptions from skill sources.
// It checks value equality, not the semantic correctness of trigger prose.
package skillmetadata

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type policyError struct{ message string }

func (e *policyError) Error() string { return e.message }

func policy(format string, args ...any) error {
	return &policyError{message: fmt.Sprintf(format, args...)}
}

// IsPolicy distinguishes missing/invalid source metadata from evaluation errors.
func IsPolicy(err error) bool {
	var p *policyError
	return errors.As(err, &p)
}

func document(data []byte) (*yaml.Node, error) {
	var node yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&node); err != nil {
		return nil, err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("expected one YAML document: %v", err)
	}
	var value any
	if err := node.Decode(&value); err != nil {
		return nil, err
	}
	if len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected a YAML mapping")
	}
	return node.Content[0], nil
}

func field(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// Description returns the decoded source scalar, retaining its YAML whitespace.
func Description(data []byte) (string, error) {
	if !utf8.Valid(data) {
		return "", policy("skill is not UTF-8")
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != "---" {
		return "", policy("missing opening skill frontmatter")
	}
	closeLine := 0
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			closeLine = i
			break
		}
	}
	if closeLine == 0 {
		return "", policy("unterminated skill frontmatter")
	}
	node, err := document([]byte(strings.Join(lines[1:closeLine], "\n") + "\n"))
	if err != nil {
		return "", policy("invalid skill frontmatter: %v", err)
	}
	desc := field(node, "description")
	if desc == nil || desc.Kind != yaml.ScalarNode || desc.Tag != "!!str" || strings.TrimSpace(desc.Value) == "" {
		return "", policy("frontmatter description must be a nonempty string")
	}
	if utf8.RuneCountInString(strings.Join(strings.Fields(desc.Value), " ")) > 1024 {
		return "", policy("normalized skill description exceeds 1024 runes")
	}
	return desc.Value, nil
}
