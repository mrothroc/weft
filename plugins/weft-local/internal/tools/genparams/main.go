// genparams emits advertised schemas from full definitions and exact suppressions.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

func run() error {
	fullDecisions, decisionPolicy, err := decisionOutputs()
	if err != nil {
		return err
	}
	used, err := paramcontract.Analyze("..", weftlocal.RegisteredParameterTypes())
	if err != nil {
		return err
	}
	files, err := filepath.Glob("full/*.json")
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no full schemas")
	}
	outputs := make(map[string][]byte, len(files)+len(fullDecisions)+2)
	for _, file := range files {
		data, generated := fullDecisions[file]
		if generated {
			outputs[file] = data
		} else {
			data, err = os.ReadFile(file)
			if err != nil {
				return err
			}
		}
		name := filepath.Base(file)
		tool := strings.TrimSuffix(name, ".json")
		data, err = paramcontract.Suppress(tool, data, paramcontract.Baseline)
		if err != nil {
			return err
		}
		data, err = withInjectedInputs(data, tool, used)
		if err != nil {
			return err
		}
		if toolvocab.ChecksArgumentPaths(tool) {
			data, err = withArgumentPaths(data, tool, used)
			if err != nil {
				return err
			}
		}
		if len(data) > 0 && data[len(data)-1] != '\n' {
			data = append(data, '\n')
		}
		outputs[name] = data
	}
	data, err := json.MarshalIndent(used, "", "  ")
	if err != nil {
		return err
	}
	outputs["../internal/paramcontract/consumed.json"] = append(data, '\n')
	outputs[decisionPolicyPath] = decisionPolicy
	for _, path := range slices.Sorted(maps.Keys(outputs)) {
		if err := os.WriteFile(path, outputs[path], 0o644); err != nil { // #nosec G703 -- fixed output paths or entries from the in-repo full schema glob
			return err
		}
	}
	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Preserve the full-schema emitter's ordering while adding neutral transport
// metadata outside properties. This is not an advertised caller parameter.
func withInjectedInputs(data []byte, tool string, used map[string]map[string]bool) ([]byte, error) {
	policy := map[string]map[string]bool{}
	for key, fields := range used {
		if !strings.HasPrefix(key, tool+".") {
			continue
		}
		for path := range fields {
			if strings.HasPrefix(path, "_") {
				action := strings.TrimPrefix(key, tool+".")
				if policy[action] == nil {
					policy[action] = map[string]bool{}
				}
				policy[action][strings.Split(path, ".")[0]] = true
			}
		}
	}
	return appendSchemaMetadata(data, "x-weft-injected-inputs", policy)
}

func withArgumentPaths(data []byte, tool string, used map[string]map[string]bool) ([]byte, error) {
	policy := map[string][]string{}
	for key, fields := range used {
		if action, ok := strings.CutPrefix(key, tool+"."); ok {
			policy[action] = slices.Sorted(maps.Keys(fields))
		}
	}
	return appendSchemaMetadata(data, toolvocab.ArgumentPaths, policy)
}

func appendSchemaMetadata(data []byte, key string, value any) ([]byte, error) {
	encoded, err := json.MarshalIndent(value, "  ", "  ")
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(data)
	out := append([]byte(nil), trimmed[:len(trimmed)-1]...)
	out = bytes.TrimRight(out, "\n ")
	out = fmt.Appendf(out, ",\n  %q: ", key)
	out = append(out, encoded...)
	out = append(out, []byte("\n}\n")...)
	return out, nil
}
