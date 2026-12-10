package docregions

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type rawRegistry struct {
	Version    int                     `yaml:"version"`
	Generators map[string]rawGenerator `yaml:"generators"`
}

type rawGenerator struct {
	Command     []string `yaml:"command"`
	Description string   `yaml:"description"`
	Target      string   `yaml:"target"`
	Timeout     string   `yaml:"timeout"`
}

// GeneratorInput describes the repository inputs selected by a registry entry.
type GeneratorInput struct {
	Target  string
	Command []string
}

// RegistryInputs loads validated generator inputs without scanning Markdown or
// executing commands. Entries are returned in registry ID order.
func RegistryInputs(root string) ([]GeneratorInput, error) {
	registry, finding := loadRegistry(root)
	if finding != nil {
		return nil, fmt.Errorf("%s: %s", finding.Code, finding.Description)
	}
	ids := make([]string, 0, len(registry.Generators))
	for id := range registry.Generators {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	inputs := make([]GeneratorInput, 0, len(ids))
	for _, id := range ids {
		entry := registry.Generators[id]
		inputs = append(inputs, GeneratorInput{Target: entry.Target, Command: entry.Command})
	}
	return inputs, nil
}

func loadRegistry(root string) (registry, *Finding) {
	path := filepath.Join(root, filepath.FromSlash(RegistryPath))
	data, err := os.ReadFile(path)
	if err != nil {
		finding := operationalFinding(
			"registry_unreadable", RegistryPath, "",
			fmt.Sprintf("Cannot read generator registry: %v", err),
			"Create and commit a valid .weft/doc-generators.yaml, then retry.",
		)
		return registry{}, &finding
	}
	if !bytes.Equal(bytes.ToValidUTF8(data, nil), data) {
		finding := operationalFinding(
			"registry_invalid_utf8", RegistryPath, "", "Generator registry is not valid UTF-8.",
			"Convert .weft/doc-generators.yaml to UTF-8.",
		)
		return registry{}, &finding
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var raw rawRegistry
	if err := decoder.Decode(&raw); err != nil {
		finding := malformedRegistryFinding(err)
		return registry{}, &finding
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("multiple YAML documents are not allowed")
		}
		finding := malformedRegistryFinding(err)
		return registry{}, &finding
	}
	if raw.Version != 1 {
		finding := malformedRegistryFinding(fmt.Errorf("version must be 1, got %d", raw.Version))
		return registry{}, &finding
	}
	if raw.Generators == nil {
		raw.Generators = map[string]rawGenerator{}
	}

	result := registry{Generators: make(map[string]generator, len(raw.Generators))}
	ids := make([]string, 0, len(raw.Generators))
	for id := range raw.Generators {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rawGen := raw.Generators[id]
		if !validID(id) {
			finding := malformedRegistryFinding(fmt.Errorf("generator id %q is invalid", id))
			return registry{}, &finding
		}
		if len(rawGen.Command) == 0 || strings.TrimSpace(rawGen.Command[0]) == "" {
			finding := malformedRegistryFinding(fmt.Errorf("generator %q requires a non-empty command argv array", id))
			return registry{}, &finding
		}
		for i, arg := range rawGen.Command {
			if strings.IndexByte(arg, 0) >= 0 {
				finding := malformedRegistryFinding(fmt.Errorf("generator %q command[%d] contains NUL", id, i))
				return registry{}, &finding
			}
		}
		target, err := normalizeTarget(rawGen.Target)
		if err != nil {
			finding := malformedRegistryFinding(fmt.Errorf("generator %q target: %w", id, err))
			return registry{}, &finding
		}
		timeout, err := time.ParseDuration(strings.TrimSpace(rawGen.Timeout))
		if err != nil || timeout <= 0 {
			finding := malformedRegistryFinding(fmt.Errorf("generator %q timeout must be a positive duration, got %q", id, rawGen.Timeout))
			return registry{}, &finding
		}
		result.Generators[id] = generator{
			ID: id, Command: append([]string(nil), rawGen.Command...),
			Description: rawGen.Description, Target: target, Timeout: timeout,
		}
	}
	return result, nil
}

func malformedRegistryFinding(err error) Finding {
	return operationalFinding(
		"malformed_registry", RegistryPath, "",
		fmt.Sprintf("Generator registry is invalid: %v", err),
		"Fix the registry schema before running generators.",
	)
}

func validID(id string) bool {
	return openMarker.MatchString("<!-- weft:generated id=" + id + " -->")
}

func normalizeTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("is required")
	}
	if filepath.IsAbs(target) {
		return "", fmt.Errorf("must be repository-relative")
	}
	clean := filepath.Clean(filepath.FromSlash(target))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("escapes the repository")
	}
	if strings.ToLower(filepath.Ext(clean)) != ".md" {
		return "", fmt.Errorf("must name a Markdown (.md) file")
	}
	return filepath.ToSlash(clean), nil
}
