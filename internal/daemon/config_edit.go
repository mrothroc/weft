package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// EnableExecutors persists only new preset selections in daemon.yaml. Explicit
// definitions win by name. It preserves unrelated YAML nodes and never writes a
// resolved Config. A duplicate request does not write. Concurrent external edits
// are not serialized; callers must not edit the same file concurrently.
func EnableExecutors(path string, names []string) ([]ExecutorDefinition, error) {
	data, mode, err := readEditableConfig(path)
	if err != nil {
		return nil, err
	}
	cfg, _, err := parseConfigData(data)
	if err != nil {
		return nil, fmt.Errorf("parsing daemon config: %w", err)
	}
	edit, err := editableConfigDocument(data)
	if err != nil {
		return nil, err
	}
	selected := edit.enabled
	var added []ExecutorDefinition
	for _, name := range names {
		def, ok := ExecutorPreset(name)
		if !ok {
			return nil, fmt.Errorf("enabled_executors: unknown preset %q", name)
		}
		if hasExecutor(cfg, name) {
			continue
		}
		added = append(added, def)
		cfg.Executors = append(cfg.Executors, def)
	}
	if len(added) == 0 {
		return nil, nil
	}
	if selected == nil {
		selected = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		edit.root.Content = append(edit.root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enabled_executors"}, selected)
	} else if selected.Tag == "!!null" {
		selected.Kind, selected.Tag, selected.Value = yaml.SequenceNode, "!!seq", ""
	}
	for _, def := range added {
		selected.Content = append(selected.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: def.Name})
	}
	encoded, err := yaml.Marshal(edit.doc)
	if err != nil {
		return nil, fmt.Errorf("encoding daemon config: %w", err)
	}
	// Validate the prospective document before writing any bytes to disk.
	if _, _, err := parseConfigData(encoded); err != nil {
		return nil, fmt.Errorf("validating daemon config: %w", err)
	}
	if err := replaceConfigFile(path, encoded, mode); err != nil {
		return nil, err
	}
	return added, nil
}

func readEditableConfig(path string) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0644, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("reading daemon config: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("daemon config %q must be a regular file, not a symlink or directory", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("reading daemon config: %w", err)
	}
	return data, info.Mode().Perm(), nil
}

// editableConfig is a decoded daemon config document plus the YAML nodes an
// in-place edit appends to. enabled and executors are the operator's literal
// nodes, so an edit preserves comments, ordering and unrelated keys instead of
// rewriting the file from a resolved Config.
type editableConfig struct {
	doc       *yaml.Node
	root      *yaml.Node
	enabled   *yaml.Node
	executors *yaml.Node
}

func editableConfigDocument(data []byte) (*editableConfig, error) {
	var doc yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("cannot edit daemon config with multiple YAML documents")
	}
	if len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: strings.TrimSpace(string(data))}}
	}
	root := doc.Content[0]
	if len(data) == 0 {
		root.HeadComment = "# Executor selections use live host presets. Requires a host supporting enabled_executors.\n# Upgrade all readers before use. An explicit executors list replaces the base list.\n# Any daemon.yaml excludes global daemon.executors; see docs/architecture/daemon-config.md."
	}
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		root.Kind, root.Tag, root.Value = yaml.MappingNode, "!!map", ""
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("cannot edit daemon config: root must be a mapping")
	}
	edit := &editableConfig{doc: &doc, root: root}
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag == "!!merge" {
			return nil, fmt.Errorf("cannot edit daemon config with root aliases or merge keys")
		}
		switch key.Value {
		case "enabled_executors":
			if value.Anchor != "" || (value.Kind != yaml.SequenceNode && value.Tag != "!!null") {
				return nil, fmt.Errorf("cannot edit enabled_executors: expected a literal sequence")
			}
			for _, item := range value.Content {
				if item.Anchor != "" || item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
					return nil, fmt.Errorf("cannot edit enabled_executors aliases or non-string entries")
				}
			}
			edit.enabled = value
		case "executors":
			if value.Anchor != "" || (value.Kind != yaml.SequenceNode && value.Tag != "!!null") {
				return nil, fmt.Errorf("cannot edit executors: expected a literal sequence")
			}
			edit.executors = value
		}
	}
	return edit, nil
}

// EnableExecutorDefinition persists one explicit executor definition in
// daemon.yaml's executors list, preserving unrelated YAML nodes. Explicit
// definitions win by name, so an existing entry is not overwritten and a
// duplicate request does not write. Concurrent external edits are not
// serialized; callers must not edit the same file concurrently.
func EnableExecutorDefinition(path string, def ExecutorDefinition) ([]ExecutorDefinition, error) {
	data, mode, err := readEditableConfig(path)
	if err != nil {
		return nil, err
	}
	_, selections, err := parseConfigData(data)
	if err != nil {
		return nil, fmt.Errorf("parsing daemon config: %w", err)
	}
	// Explicit definitions win by name against the entries the file literally
	// declares, never against presets named in enabled_executors or the implicit
	// default host executor that parseConfigData resolves into cfg.Executors.
	if hasExplicitExecutor(selections, def.Name) {
		return nil, nil
	}
	edit, err := editableConfigDocument(data)
	if err != nil {
		return nil, err
	}
	node := &yaml.Node{}
	if err := node.Encode(def); err != nil {
		return nil, fmt.Errorf("encoding executor definition: %w", err)
	}
	if edit.executors == nil {
		edit.executors = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		edit.root.Content = append(edit.root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "executors"}, edit.executors)
	} else if edit.executors.Tag == "!!null" {
		edit.executors.Kind, edit.executors.Tag, edit.executors.Value = yaml.SequenceNode, "!!seq", ""
	}
	edit.executors.Content = append(edit.executors.Content, node)
	encoded, err := yaml.Marshal(edit.doc)
	if err != nil {
		return nil, fmt.Errorf("encoding daemon config: %w", err)
	}
	// Validate the prospective document before writing any bytes to disk.
	if _, _, err := parseConfigData(encoded); err != nil {
		return nil, fmt.Errorf("validating daemon config: %w", err)
	}
	if err := replaceConfigFile(path, encoded, mode); err != nil {
		return nil, err
	}
	return []ExecutorDefinition{def}, nil
}

func replaceConfigFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("creating daemon config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".daemon-config-*")
	if err != nil {
		return fmt.Errorf("creating temporary daemon config: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("setting daemon config permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing daemon config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing daemon config: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replacing daemon config: %w", err)
	}
	return nil
}
