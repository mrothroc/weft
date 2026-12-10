package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// jsonConfig wraps the parsed JSON document for clients that store their MCP
// servers under a top-level "mcpServers" object (claude-code, cursor). We
// preserve the entire document rather than just the mcpServers key so that
// other top-level fields (e.g. claude-code's user settings, OAuth state) are
// not dropped on round-trip.
//
// Internally the document is a map[string]any. This is deliberate: we can't
// know all the keys claude-code/cursor might add over time, and using a
// strongly-typed struct would silently drop unknown fields on Marshal.
type jsonConfig struct {
	// doc is the entire parsed JSON object. Always non-nil; an empty file
	// yields an empty map.
	doc map[string]any
}

func (c *jsonConfig) isConfig() {}

// jsonServerEntry is the per-server schema. claude-code expects type:"stdio";
// cursor accepts (and ignores) type. We always set it for consistency — it
// is harmless when present and required when absent (claude-code).
type jsonServerEntry struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// readJSONConfig parses path into a jsonConfig. A missing or empty file
// yields an empty config (not an error). Malformed JSON is a hard error so
// the caller doesn't accidentally overwrite a config they can't parse.
func readJSONConfig(path string) (*jsonConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &jsonConfig{doc: map[string]any{}}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return &jsonConfig{doc: map[string]any{}}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return &jsonConfig{doc: doc}, nil
}

// upsertJSON inserts or replaces the named server entry. includeType controls
// whether the rendered server entry has a "type":"stdio" field — claude-code
// requires it; cursor doesn't care but tolerates it.
func upsertJSON(c *jsonConfig, name string, s MCPServer, includeType bool) (*jsonConfig, error) {
	servers := getServersMap(c)
	entry := jsonServerEntry{
		Command: s.Command,
		Args:    append([]string(nil), s.Args...),
		Env:     copyStringMap(s.Env),
	}
	if includeType {
		entry.Type = "stdio"
	}
	// Round-trip through json so the stored representation matches what
	// Render will emit. This also normalizes the value type to map[string]any
	// (rather than jsonServerEntry) so subsequent Upserts with includeType=false
	// don't accidentally drop the field.
	asMap, err := structToMap(entry)
	if err != nil {
		return nil, err
	}
	servers[name] = asMap
	c.doc["mcpServers"] = servers
	return c, nil
}

// removeJSON deletes the named server. Idempotent: missing entry is fine.
// If the resulting mcpServers map is empty, we keep an empty object rather
// than deleting the key — preserves the user's intent to use the config
// for MCP and matches what the upstream tools produce.
func removeJSON(c *jsonConfig, name string) (*jsonConfig, error) {
	servers := getServersMap(c)
	delete(servers, name)
	c.doc["mcpServers"] = servers
	return c, nil
}

// renderJSON serializes the config with stable, human-readable formatting.
// We use 2-space indent and trailing newline to match what claude-code and
// cursor produce when they write the file themselves.
func renderJSON(c *jsonConfig) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c.doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeJSON atomically writes the rendered config. It creates parent
// directories as needed and uses a tmp+rename so concurrent readers don't
// see a half-written file.
func writeJSON(path string, c *jsonConfig) error {
	data, err := renderJSON(c)
	if err != nil {
		return err
	}
	return atomicWrite(path, data, 0o600)
}

// getServersMap returns the mcpServers child object, creating it if absent.
// The value is always map[string]any, regardless of whether it was newly
// created or read from disk (after json.Unmarshal of an object).
func getServersMap(c *jsonConfig) map[string]any {
	raw, ok := c.doc["mcpServers"]
	if !ok || raw == nil {
		return map[string]any{}
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	// If somebody hand-edited the config and made mcpServers a non-object,
	// we replace it. Preserving an invalid value would just propagate the
	// breakage. The user's other top-level keys are still preserved.
	return map[string]any{}
}

// structToMap round-trips v through JSON to get a map[string]any. We use
// this for entry values so the stored doc has uniform types (no mixed
// jsonServerEntry / map[string]any), which keeps Render output deterministic.
func structToMap(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func copyStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// atomicWrite writes data to path via tmpfile+rename. Parent dirs are
// created with 0o755. This is shared by all adapters (JSON and TOML).
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".weft-install-*.tmp")
	if err != nil {
		return fmt.Errorf("create tmp in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	// On any error after CreateTemp we want to clean up the tmpfile.
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write tmp: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod tmp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close tmp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename tmp to %s: %w", path, err)
	}
	cleanup = false
	return nil
}
