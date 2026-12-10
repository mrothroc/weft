package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Mapping value types for workflow YAML. We use raw yaml.Node tree navigation
// rather than struct field tags so that key PRESENCE is detectable even when
// the value is null (a *yaml.Node struct field coalesces null to nil, the same
// as an absent key).

type ciFilter struct {
	Branches []string `yaml:"branches"`
}

type releasePush struct {
	Tags []string `yaml:"tags"`
}

// documentMapping returns the root MAPPING node of a parsed YAML document, or
// an error naming what was wrong. A yaml.Node from yaml.Unmarshal is a
// DocumentNode whose single child is the document's value, so reading that
// child directly panics for an empty or comment-only document (no children at
// all) and would then hand a non-mapping node to a key lookup. Every reader in
// this file must go through here: a degenerate workflow file has to fail LOUDLY
// with a message a human can act on, never panic.
func documentMapping(root *yaml.Node, what string) (*yaml.Node, error) {
	if root == nil || len(root.Content) == 0 {
		return nil, fmt.Errorf("%s: empty document", what)
	}
	mapping := root.Content[0]
	if mapping == nil {
		return nil, fmt.Errorf("%s: empty document", what)
	}
	if mapping.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: root is not a YAML mapping (got %s); a workflow file must be a mapping with 'on' and 'jobs' keys", what, yamlKindName(mapping.Kind))
	}
	return mapping, nil
}

// yamlKindName renders a yaml.Kind for an error message.
func yamlKindName(kind yaml.Kind) string {
	switch kind {
	case yaml.DocumentNode:
		return "a document"
	case yaml.SequenceNode:
		return "a sequence"
	case yaml.MappingNode:
		return "a mapping"
	case yaml.ScalarNode:
		return "a scalar"
	case yaml.AliasNode:
		return "an alias"
	default:
		return fmt.Sprintf("kind %d", kind)
	}
}

// findChildNode looks up key in a MappingNode and returns its child node.
// Returns nil when the key is absent (not when the value is null — a null
// scalar produces a non-nil *yaml.Node with Kind=ScalarNode and Tag="!!null").
func findChildNode(mapping *yaml.Node, key string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(mapping.Content)-1; i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// decodeInto decodes a yaml.Node into the given typed value. The node may be a
// null scalar (Kind=ScalarNode, Tag="!!null"), in which case Decode produces
// the zero value of the target type.
func decodeInto[T any](node *yaml.Node, target *T) error {
	if err := node.Decode(target); err != nil {
		return fmt.Errorf("decoding node: %w", err)
	}
	return nil
}

// collectRunSteps extracts all run step commands from a ci.yml workflow
// represented as a yaml.Node, iterating jobs in sorted name order for
// deterministic output.
func collectRunSteps(root *yaml.Node) ([]string, error) {
	mapping, err := documentMapping(root, "ci.yml")
	if err != nil {
		return nil, err
	}
	onNode := findChildNode(mapping, "on")
	if onNode == nil {
		return nil, fmt.Errorf("missing 'on' key")
	}
	// The jobs are siblings of 'on', not children.
	var jobsNode *yaml.Node
	for i := 0; i < len(mapping.Content)-1; i += 2 {
		if mapping.Content[i].Value == "jobs" {
			jobsNode = mapping.Content[i+1]
			break
		}
	}
	if jobsNode == nil {
		return nil, fmt.Errorf("missing 'jobs' key")
	}

	// Collect job names for sorted iteration.
	type jobEntry struct {
		name string
		node *yaml.Node
	}
	var entries []jobEntry
	for i := 0; i < len(jobsNode.Content)-1; i += 2 {
		entries = append(entries, jobEntry{
			name: jobsNode.Content[i].Value,
			node: jobsNode.Content[i+1],
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].name < entries[j].name
	})

	var steps []string
	for _, entry := range entries {
		stepsNode := findChildNode(entry.node, "steps")
		if stepsNode == nil || stepsNode.Kind != yaml.SequenceNode {
			continue
		}
		for _, stepNode := range stepsNode.Content {
			runNode := findChildNode(stepNode, "run")
			if runNode == nil {
				continue
			}
			var run string
			if err := runNode.Decode(&run); err != nil {
				return nil, fmt.Errorf("decoding run value: %w", err)
			}
			run = strings.TrimSpace(run)
			if run != "" {
				steps = append(steps, run)
			}
		}
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("no run steps found in ci.yml jobs")
	}
	return sortedUnique(steps), nil
}

// parseCIWorkflow reads ci.yml and returns:
//   - trigger descriptions (e.g. "push to main", "pull_request to main")
//   - all check step run commands, sorted (e.g. ["make check"])
func parseCIWorkflow(path string) ([]string, []string, error) {
	data, err := readWorkflowFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading ci.yml: %w", err)
	}

	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, nil, fmt.Errorf("parsing ci.yml: %w", err)
	}

	mapping, err := documentMapping(&root, "ci.yml")
	if err != nil {
		return nil, nil, err
	}

	onNode := findChildNode(mapping, "on")
	if onNode == nil {
		return nil, nil, fmt.Errorf("ci.yml missing 'on' key")
	}

	var triggers []string

	if findChildNode(onNode, "public") != nil {
		triggers = append(triggers, "repository publication")
	}

	pushNode := findChildNode(onNode, "push")
	if pushNode != nil {
		var filter ciFilter
		if err := decodeInto(pushNode, &filter); err != nil {
			return nil, nil, fmt.Errorf("%s: decoding push filter: %w", path, err)
		}
		if len(filter.Branches) == 0 {
			return nil, nil, fmt.Errorf("%s: push event is present but its branch list is empty; a push with no branch filter triggers on every branch and must be rendered manually", path)
		}
		triggers = append(triggers, fmt.Sprintf("push to %s", formatList(filter.Branches)))
	}

	prNode := findChildNode(onNode, "pull_request")
	if prNode != nil {
		var filter ciFilter
		if err := decodeInto(prNode, &filter); err != nil {
			return nil, nil, fmt.Errorf("%s: decoding pull_request filter: %w", path, err)
		}
		if len(filter.Branches) == 0 {
			return nil, nil, fmt.Errorf("%s: pull_request event is present but its branch list is empty; a pull_request with no branch filter triggers on every branch and must be rendered manually", path)
		}
		triggers = append(triggers, fmt.Sprintf("pull_request to %s", formatList(filter.Branches)))
	}

	checkSteps, err := collectRunSteps(&root)
	if err != nil {
		return triggers, nil, err
	}

	return triggers, checkSteps, nil
}

// parseReleaseWorkflow reads release.yml and returns trigger descriptions (e.g.
// "tags matching v*").
func parseReleaseWorkflow(path string) ([]string, error) {
	data, err := readWorkflowFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading release.yml: %w", err)
	}

	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parsing release.yml: %w", err)
	}

	mapping, err := documentMapping(&root, "release.yml")
	if err != nil {
		return nil, err
	}

	onNode := findChildNode(mapping, "on")
	if onNode == nil {
		return nil, fmt.Errorf("release.yml missing 'on' key")
	}

	var triggers []string

	pushNode := findChildNode(onNode, "push")
	if pushNode != nil {
		var push releasePush
		if err := decodeInto(pushNode, &push); err != nil {
			return nil, fmt.Errorf("%s: decoding push: %w", path, err)
		}
		if len(push.Tags) == 0 {
			return nil, fmt.Errorf("%s: push event is present but its tags list is empty; a push with no tag filter triggers on every tag and must be rendered manually", path)
		}
		quoted := make([]string, len(push.Tags))
		for i, tag := range push.Tags {
			quoted[i] = "`" + tag + "`"
		}
		triggers = append(triggers, fmt.Sprintf("tags matching %s", formatList(quoted)))
	}

	return triggers, nil
}

func formatList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	default:
		return strings.Join(items, " and ")
	}
}

// readWorkflowFile reads the selected workflow, confining the leaf lookup to its
// chosen parent directory. The generator intentionally accepts caller-selected
// workflow locations; it does not grant access outside that selected parent.
func readWorkflowFile(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(filepath.Clean(path)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(filepath.Base(path))
}
