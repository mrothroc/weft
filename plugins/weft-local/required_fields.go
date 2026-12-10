package weftlocal

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// requiredContract is the dispatch-time required-parameter contract: for every
// "tool.action", the schema-required keys in the schema's own order, and the
// subset of those a non-blank legacy `id` is allowed to satisfy.
//
// It is derived entirely from shipped artifacts — the embedded derived schema
// (schemas/<tool>.json) and paramcontract's runtime consumption table — so it
// cannot drift from what the host advertises, and adding a required field to a
// schema enforces it with no Go change.
type requiredContract struct {
	keys []string
	// aliasOK is parallel to keys: aliasOK[i] reports whether a non-blank `id`
	// satisfies keys[i].
	aliasOK []bool
}

// requiredSchemaSources is the single seam between the required-parameter
// contract and the embedded derived schemas. Production points at the generated
// bundle; a test substitutes a reader to prove the contract is DERIVED from the
// schema rather than restated in Go.
var requiredSchemaSources = struct {
	names func() ([]string, error)
	read  func(name string) ([]byte, error)
}{names: schemas.Names, read: schemas.Read}

// requiredContractsFor memoizes the derived contract table.
//
// It is a resettable cache rather than sync.OnceValues so a test can invalidate
// the memo after substituting requiredSchemaSources; production never resets it.
var requiredContractsFor = &requiredContractCache{}

type requiredContractCache struct {
	mu     sync.Mutex
	loaded bool
	table  map[string]requiredContract
	err    error
}

func (c *requiredContractCache) load() (map[string]requiredContract, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		c.table, c.err = requiredContracts()
		c.loaded = true
	}
	return c.table, c.err
}

func (c *requiredContractCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loaded = false
	c.table = nil
	c.err = nil
}

// requiredContracts loads and indexes every embedded derived schema ONCE.
//
// Two independent derived facts must agree before `id` may satisfy a required
// field: the schema property must declare "id" among its x-weft-cli-aliases, and
// the consumed-parameter contract must list `id` as consumed for that action.
// Both are generated; nothing here is hand-listed, and where they disagree the
// field is enforced strictly (the safe direction).
func requiredContracts() (map[string]requiredContract, error) {
	names, err := requiredSchemaSources.names()
	if err != nil {
		return nil, err
	}
	consumed := paramcontract.RuntimeContracts()
	out := make(map[string]requiredContract)
	for _, tool := range names {
		raw, err := requiredSchemaSources.read(tool)
		if err != nil {
			return nil, fmt.Errorf("read schema %q: %w", tool, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse schema %q: %w", tool, err)
		}
		rootProps, _ := doc["properties"].(map[string]any)
		if variants, ok := doc["oneOf"].([]any); ok {
			for _, v := range variants {
				variant, ok := v.(map[string]any)
				if !ok {
					continue
				}
				props, _ := variant["properties"].(map[string]any)
				action := schemaAction(props)
				if action == "" {
					continue
				}
				addRequiredContract(out, tool, action, variant["required"], mergeProps(rootProps, props), consumed)
			}
			continue
		}
		// A leaf schema with no action discriminator (export, import): the tool
		// name IS the action and the root node carries `required`.
		addRequiredContract(out, tool, tool, doc["required"], rootProps, consumed)
	}
	return out, nil
}

func addRequiredContract(out map[string]requiredContract, tool, action string, required any, props map[string]any, consumed map[string]map[string]bool) {
	names, _ := required.([]any)
	var keys []string
	var aliasOK []bool
	for _, n := range names {
		name, ok := n.(string)
		if !ok || name == "action" {
			continue
		}
		keys = append(keys, name)
		aliasOK = append(aliasOK, schemaIDAliasesProp(props, name) && consumed[tool+"."+action]["id"])
	}
	if len(keys) > 0 {
		out[tool+"."+action] = requiredContract{keys: keys, aliasOK: aliasOK}
	}
}

// schemaAction returns the action a schema branch discriminates on: an action
// `const`, or a single-valued `enum`. Anything else is not attributable to a
// handler and is skipped by the caller.
func schemaAction(props map[string]any) string {
	action, _ := props["action"].(map[string]any)
	if action == nil {
		return ""
	}
	if c, ok := action["const"].(string); ok {
		return c
	}
	if enum, ok := action["enum"].([]any); ok && len(enum) == 1 {
		if s, ok := enum[0].(string); ok {
			return s
		}
	}
	return ""
}

func mergeProps(root, branch map[string]any) map[string]any {
	merged := make(map[string]any, len(root)+len(branch))
	for k, v := range root {
		merged[k] = v
	}
	for k, v := range branch {
		merged[k] = v
	}
	return merged
}

// schemaIDAliasesProp reports whether the schema property named by field
// declares the legacy `id` among its x-weft-cli-aliases.
func schemaIDAliasesProp(props map[string]any, field string) bool {
	prop, _ := props[field].(map[string]any)
	if prop == nil {
		return false
	}
	aliases, _ := prop["x-weft-cli-aliases"].([]any)
	for _, a := range aliases {
		if s, ok := a.(string); ok && s == "id" {
			return true
		}
	}
	return false
}

// schemaContract returns the derived contract for tool.action. A load failure is
// reported rather than swallowed: the check fails CLOSED, so an unreadable
// schema cannot silently disable required-field enforcement.
func (p *Plugin) schemaContract(toolName, action string) (requiredContract, error) {
	table, err := requiredContractsFor.load()
	if err != nil {
		return requiredContract{}, invalidParams("required-parameter contract unavailable: %v", err)
	}
	return table[toolName+"."+action], nil
}

// refuseMissingRequiredFields enforces the derived contract for one request. It
// runs BEFORE handler lookup, decode, preconditions, scope gates and store
// access, so a missing field can never reach a store filter where "" means "no
// filter" and returns an unscoped list.
//
// A required key must be present on the wire and not JSON null. When its value
// is a JSON string it must also be non-blank as judged by isBlank (plugin.go).
// 0, false, {} and [] are PRESENT. A non-blank legacy `id` satisfies a key only
// when the contract allows it. The FIRST missing key in schema order is named.
func (p *Plugin) refuseMissingRequiredFields(toolName, action string, params json.RawMessage) error {
	contract, err := p.schemaContract(toolName, action)
	if err != nil {
		return err
	}
	if len(contract.keys) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(params, &obj); err != nil {
		// The dispatch entry point rejects a non-object before this point; a
		// non-object here is reported by the decode step, not this check.
		return nil
	}
	legacyID := rawStringField(obj, "id")
	for i, key := range contract.keys {
		if rawPresent(obj, key) {
			continue
		}
		if contract.aliasOK[i] && !isBlank(legacyID) {
			continue
		}
		return invalidParams("missing required field: %s", key)
	}
	return nil
}

// rawPresent reports whether key is on the wire and not JSON null. A string
// value must also be non-blank, judged by isBlank (plugin.go) so this check and
// the handler-side requireFields cannot drift; every other JSON type is present
// as-is, so 0, false, {} and [] count.
func rawPresent(obj map[string]json.RawMessage, key string) bool {
	raw, ok := obj[key]
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(string(raw))
	if isBlank(trimmed) || trimmed == "null" {
		return false
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return true // malformed string: leave it to decode
		}
		return !isBlank(s)
	}
	return true
}

// rawStringField returns a JSON string field's value, or "" when absent or not
// a string.
func rawStringField(obj map[string]json.RawMessage, key string) string {
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}
