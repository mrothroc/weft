package paramcontract

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
)

//go:embed consumed.json
var encodedContracts []byte

var contracts = func() map[string]map[string]bool {
	var out map[string]map[string]bool
	if err := json.Unmarshal(encodedContracts, &out); err != nil {
		panic(err)
	}
	return out
}()

// RuntimeContracts exposes a copy for the source-vs-shipped contract guard.
func RuntimeContracts() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for key, props := range contracts {
		out[key] = map[string]bool{}
		for p, v := range props {
			out[key][p] = v
		}
	}
	return out
}

// RefuseUnknown runs before typed JSON decoding, including on null/zero-valued
// inputs. Accepting a key never depends on whether its value is truthy.
func RefuseUnknown(key string, raw json.RawMessage) error {
	if err := jsonstrict.Validate(raw, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return err
	}
	allowed, ok := contracts[key]
	if !ok {
		return fmt.Errorf("%s has no generated parameter contract; regenerate schemas", key)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("parse request: %w", err)
	}
	if obj == nil {
		return fmt.Errorf("request must be an object")
	}
	return checkObject(key, "", obj, allowed)
}
func checkObject(key, prefix string, obj map[string]json.RawMessage, allowed map[string]bool) error {
	names := make([]string, 0, len(obj))
	for name := range obj {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := prefix + name
		if allowed[path] {
			continue
		}
		hasChildren := false
		for candidate := range allowed {
			if strings.HasPrefix(candidate, path+".") {
				hasChildren = true
				break
			}
		}
		if !hasChildren {
			return fmt.Errorf("%s: parameter %q is not consumed by this action; remove it", key, path)
		}
		var child map[string]json.RawMessage
		if err := json.Unmarshal(obj[name], &child); err != nil {
			return fmt.Errorf("parameter %q must be an object: %w", path, err)
		}
		if err := checkObject(key, path+".", child, allowed); err != nil {
			return err
		}
	}
	return nil
}
