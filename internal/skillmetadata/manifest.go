package skillmetadata

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/internal/storepaths"
)

// Skill binds the published description to its canonical declared source.
type Skill struct {
	Plugin, ID, Path, SourcePath, Actual, Expected string
}

// Result is a prepared manifest update; preparing never writes any file.
type Result struct {
	Path         string
	Data, Before []byte
	Skills       []Skill
}

func sourceDescription(dir, path string) (string, string, error) {
	if path == "" || filepath.IsAbs(path) || filepath.Clean(path) == ".." || strings.HasPrefix(filepath.Clean(path), ".."+string(filepath.Separator)) {
		return "", "", policy("skill path escapes plugin root: %q", path)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", err
	}
	source, err := filepath.EvalSymlinks(filepath.Join(dir, path))
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(root, source)
	if err != nil {
		return "", "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", policy("skill symlink escapes plugin root: %q", path)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return "", "", err
	}
	desc, err := Description(data)
	return filepath.Join(dir, path), desc, err
}

// PrepareManifest derives all skill descriptions without altering membership or sources.
func PrepareManifest(path string, data []byte) (Result, error) {
	result := Result{Path: path, Before: data, Data: data}
	node, err := document(data)
	if err != nil {
		return result, fmt.Errorf("%s: %w", path, err)
	}
	name := field(node, "name")
	list := field(field(node, "bundle"), "skills")
	if list == nil {
		return result, nil
	}
	if name == nil || name.Value == "" {
		return result, policy("%s: missing plugin name", path)
	}
	if list.Kind != yaml.SequenceNode {
		return result, policy("%s: skills must be a sequence", path)
	}
	seen := make(map[string]bool)
	for _, entry := range list.Content {
		id, source := field(entry, "id"), field(entry, "path")
		if id == nil || source == nil || id.Tag != "!!str" || source.Tag != "!!str" || id.Value == "" || seen[id.Value] {
			return result, policy("%s: skill requires unique string id and path", path)
		}
		seen[id.Value] = true
		sourcePath, expected, err := sourceDescription(filepath.Dir(path), source.Value)
		if err != nil {
			return result, fmt.Errorf("%s: %s/%s source %s: %w", path, name.Value, id.Value, source.Value, err)
		}
		desc := field(entry, "description")
		actual := ""
		if desc != nil {
			if desc.Kind != yaml.ScalarNode || desc.Tag != "!!str" {
				return result, policy("%s: %s/%s description must be a string", path, name.Value, id.Value)
			}
			actual = desc.Value
		}
		result.Skills = append(result.Skills, Skill{name.Value, id.Value, source.Value, sourcePath, actual, expected})
	}
	if len(result.Skills) == 0 {
		return result, nil
	}
	if filepath.Ext(path) == ".json" {
		result.Data, err = renderJSON(data, list, result.Skills)
	} else {
		result.Data, err = renderYAML(data, node, list, result.Skills)
	}
	if err == nil {
		err = validateRendered(node, result.Data, result.Skills)
	}
	return result, err
}

// Check the complete decoded output before permitting a write. This catches
// unfamiliar layouts and aliases that could otherwise alter unrelated fields.
func validateRendered(node *yaml.Node, data []byte, skills []Skill) error {
	var before, after map[string]any
	if err := node.Decode(&before); err != nil {
		return err
	}
	rendered, err := document(data)
	if err != nil {
		return policy("generated manifest is invalid: %v", err)
	}
	if err := rendered.Decode(&after); err != nil {
		return err
	}
	bundle, ok := before["bundle"].(map[string]any)
	if !ok {
		return policy("unsupported bundle mapping")
	}
	entries, ok := bundle["skills"].([]any)
	if !ok {
		return policy("unsupported skill sequence")
	}
	for i, entry := range entries {
		mapping, ok := entry.(map[string]any)
		if !ok {
			return policy("unsupported skill mapping")
		}
		mapping["description"] = skills[i].Expected
	}
	if !reflect.DeepEqual(before, after) {
		return policy("generation would alter metadata other than skill descriptions")
	}
	return nil
}

// WriteResult preserves mode and refuses concurrent edits before atomic replacement.
func WriteResult(result Result) (out error) {
	checked, err := storepaths.RefuseProtectedDestination(result.Path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { out = errors.Join(out, checked.Close()) }()

	current, err := os.ReadFile(result.Path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, result.Before) {
		return fmt.Errorf("%s changed during generation", result.Path)
	}
	if bytes.Equal(current, result.Data) {
		return nil
	}
	info, err := os.Stat(result.Path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(checked.Path), ".skill-descriptions-*")
	if err != nil {
		return err
	}
	defer func() { _ = checked.Root.Remove(filepath.Base(tmp.Name())) }()
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(result.Data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err = checked.VerifyPath(); err != nil {
		return err
	}
	return checked.Root.Rename(filepath.Base(tmp.Name()), checked.Name)
}
