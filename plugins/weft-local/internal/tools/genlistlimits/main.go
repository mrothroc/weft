// Command genlistlimits derives the page-size contract of weft-local's
// paginating MCP actions in the full schemas from the pagination constants that
// actually govern them.
//
// The constants are IMPORTED rather than parsed: a removed or renamed constant
// is a compile error, so a degenerate (empty) extraction cannot be emitted and
// reported as success.
//
// Every action selected with -actions is clamped by weft-local's single
// parsePagination helper (mcp.DefaultLimit / mcp.MaxLimit), so the same derived
// contract is true for each of them. Deriving it from one constant pair keeps
// the machine-readable keywords (default/minimum/maximum) in the schema, so the
// host can render the numbers generically and the descriptions carry no digits.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/storepaths"
)

const (
	// limitDescription / offsetDescription are fallbacks used only when a
	// property carries no description at all: the generator normally keeps the
	// author's prose and only removes a hand-copied numeric parenthetical.
	limitDescription  = "Maximum number of items to return"
	offsetDescription = "Number of items to skip for pagination"
	// constKey is the key that opens an action branch discriminator.
	constKey = `"const":`
)

// defaultActions are the actions rewritten when -actions is not given.
var defaultActions = []string{"list"}

func main() {
	schema := flag.String("schema", "plugins/weft-local/schemas/full/releases.json", "full schema path to rewrite")
	actions := flag.String("actions", strings.Join(defaultActions, ","), "comma-separated action names whose page-size contract is derived")
	flag.Parse()
	if err := generate(*schema, splitActions(*actions)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// splitActions parses the comma-separated -actions value, trimming blanks.
func splitActions(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// actionMarker builds the byte marker identifying the oneOf branch for an
// action, tolerating the spacing variants used in the full schemas.
func actionMarker(action string) string {
	return `"const": "` + action + `"`
}

// generate rewrites the `limit` and `offset` properties of each requested
// action branch of the schema at path. It fails loudly and writes nothing on
// every degenerate case.
func generate(path string, actions []string) error {
	if mcp.DefaultLimit < 1 {
		return fmt.Errorf("genlistlimits: mcp.DefaultLimit=%d must be >= 1", mcp.DefaultLimit)
	}
	if mcp.MaxLimit < mcp.DefaultLimit {
		return fmt.Errorf("genlistlimits: mcp.MaxLimit=%d must be >= mcp.DefaultLimit=%d", mcp.MaxLimit, mcp.DefaultLimit)
	}
	if len(actions) == 0 {
		return fmt.Errorf("genlistlimits: no actions requested")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("genlistlimits: read %s: %w", path, err)
	}
	if !json.Valid(data) {
		return fmt.Errorf("genlistlimits: %s is not valid JSON", path)
	}

	newline := []byte("\n")
	if bytes.Contains(data, []byte("\r\n")) {
		newline = []byte("\r\n")
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	}

	// Every requested action must resolve to exactly one branch, and all
	// rewrites are applied to an in-memory copy so a failure at any point
	// leaves the file byte-identical.
	for _, action := range actions {
		marker := actionMarker(action)
		if n := bytes.Count(data, []byte(marker)); n != 1 {
			return fmt.Errorf("genlistlimits: %s: requested action %q must match exactly one branch, found %d", path, action, n)
		}
	}

	out := data
	for _, action := range actions {
		marker := actionMarker(action)
		markerIdx := bytes.Index(out, []byte(marker))
		fallback := map[string]string{
			"limit":  limitDescription,
			"offset": offsetDescription,
		}
		for _, key := range []string{"limit", "offset"} {
			rewritten, err := rewriteProperty(out, markerIdx+len(marker), key, fallback[key], action)
			if err != nil {
				return fmt.Errorf("genlistlimits: %s: %w", path, err)
			}
			out = rewritten
		}
	}

	result := out
	if bytes.Equal(newline, []byte("\r\n")) {
		result = bytes.ReplaceAll(result, []byte("\n"), []byte("\r\n"))
	}
	if err := validateRewrite(path, result); err != nil {
		return err
	}
	return writeLimitsOutput(path, result, 0o644)
}

// validateRewrite checks the bytes a rewrite is about to write. Every path that
// cannot prove the rewrite is well-formed returns an error: an unevaluable
// result must never be written and reported as success.
func validateRewrite(path string, result []byte) error {
	if !json.Valid(result) {
		return fmt.Errorf("genlistlimits: %s: rewrite produced invalid JSON", path)
	}
	dup, err := hasDuplicateKeys(result)
	if err != nil {
		return fmt.Errorf("genlistlimits: %s: cannot validate rewrite: %w", path, err)
	}
	if dup {
		return fmt.Errorf("genlistlimits: %s: rewrite produced duplicate JSON keys", path)
	}
	return nil
}

// rewriteProperty replaces the named property object inside the action branch
// identified by branchStart with the derived integer page-size contract. It
// preserves key order, the surrounding bytes and the author's description
// with any hand-copied numeric parenthetical removed.
func rewriteProperty(data []byte, branchStart int, key string, fallback string, action string) ([]byte, error) {
	propKey := `"` + key + `": {`
	rel := bytes.Index(data[branchStart:], []byte(propKey))
	if rel < 0 {
		return nil, fmt.Errorf("action %q branch has no %s property", action, propKey)
	}
	propIdx := branchStart + rel

	// The property must belong to this branch: no other action branch may have
	// started between the marker and the property.
	if bytes.Contains(data[branchStart:propIdx], []byte(constKey)) {
		return nil, fmt.Errorf("first %s is not inside the %q branch", propKey, action)
	}

	openIdx := propIdx + bytes.IndexByte(data[propIdx:], '{')
	closeIdx, err := matchBrace(data, openIdx)
	if err != nil {
		return nil, err
	}
	indent, err := lineIndent(data, propIdx)
	if err != nil {
		return nil, err
	}

	existing := map[string]any{}
	if err := json.Unmarshal(data[openIdx:closeIdx+1], &existing); err != nil {
		return nil, fmt.Errorf("%s property is not a JSON object: %w", propKey, err)
	}
	description := fallback
	if d, ok := existing["description"].(string); ok {
		if stripped := stripNumericParenthetical(d); stripped != "" {
			description = stripped
		}
	}

	inner := indent + "  "
	var block bytes.Buffer
	block.WriteString(propKey)
	block.WriteByte('\n')
	fmt.Fprintf(&block, "%s\"type\": \"integer\",\n", inner)
	fmt.Fprintf(&block, "%s\"description\": %q,\n", inner, description)
	if key == "limit" {
		fmt.Fprintf(&block, "%s\"default\": %d,\n", inner, mcp.DefaultLimit)
		fmt.Fprintf(&block, "%s\"minimum\": 1,\n", inner)
		fmt.Fprintf(&block, "%s\"maximum\": %d\n", inner, mcp.MaxLimit)
	} else {
		fmt.Fprintf(&block, "%s\"default\": 0,\n", inner)
		fmt.Fprintf(&block, "%s\"minimum\": 0\n", inner)
	}
	block.WriteString(indent)
	block.WriteByte('}')

	var out bytes.Buffer
	out.Write(data[:propIdx])
	out.Write(block.Bytes())
	out.Write(data[closeIdx+1:])
	return out.Bytes(), nil
}

// numericParenthetical matches a trailing parenthetical that hand-copies a
// number the schema now declares as a keyword, e.g. " (default 0)" or
// " (default 50, max 200)".
var numericParenthetical = regexp.MustCompile(`\s*\((?:default|max|maximum|min|minimum)\s+[^)]*\)`)

// stripNumericParenthetical removes hand-copied numeric parentheticals from a
// description and collapses the resulting whitespace.
func stripNumericParenthetical(description string) string {
	stripped := numericParenthetical.ReplaceAllString(description, "")
	return strings.TrimSpace(stripped)
}

// matchBrace returns the index of the '}' matching the '{' at openIdx,
// respecting JSON string literals and escapes.
func matchBrace(data []byte, openIdx int) (int, error) {
	if openIdx < 0 || openIdx >= len(data) || data[openIdx] != '{' {
		return 0, fmt.Errorf("no object to match at the property")
	}
	depth := 0
	inString := false
	escaped := false
	for i := openIdx; i < len(data); i++ {
		c := data[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, fmt.Errorf("unterminated object at the property")
}

// lineIndent returns the leading whitespace of the line containing keyIdx.
func lineIndent(data []byte, keyIdx int) (string, error) {
	start := bytes.LastIndexByte(data[:keyIdx], '\n') + 1
	lead := data[start:keyIdx]
	for _, b := range lead {
		if b != ' ' && b != '\t' {
			return "", fmt.Errorf("property is not the first token on its line")
		}
	}
	return string(lead), nil
}

// hasDuplicateKeys reports whether the JSON document declares any object key
// more than once. Go's decoder keeps the last duplicate silently, so this
// needs a token scan rather than an unmarshal.
//
// The scan descends the document structurally: an object's keys are read in
// KEY position between `{` and `}`, so a key map lives in the object's own
// recursive frame and no key/value toggle state exists to get out of sync.
// Repeated string values, array elements and the same key in sibling objects
// are therefore never mistaken for duplicates.
//
// A document the scan cannot fully evaluate (malformed JSON, a non-string key,
// trailing tokens after the single top-level value) returns an error rather
// than false: "could not evaluate" must never read as "no duplicates".
func hasDuplicateKeys(raw []byte) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dup, err := scanValueForDuplicateKey(dec)
	if err != nil {
		return false, err
	}
	if dup {
		return true, nil
	}
	// Exactly one top-level value is expected. A trailing token means the input
	// is not the single JSON document we think we are validating, so the scan
	// cannot claim it has no duplicate keys.
	if _, err := dec.Token(); err != io.EOF {
		return false, fmt.Errorf("unexpected token after the top-level JSON value")
	}
	return false, nil
}

// scanValueForDuplicateKey reads one JSON value and reports whether any
// object within it declares the same key twice.
func scanValueForDuplicateKey(dec *json.Decoder) (bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return false, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		// Scalar value: nothing to scan.
		return false, nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return false, err
			}
			key, ok := keyTok.(string)
			if !ok {
				return false, fmt.Errorf("object key is not a string")
			}
			if seen[key] {
				return true, nil
			}
			seen[key] = true
			// The key's value is scanned in its own frame; a nested object
			// gets its own key set, so a key repeated across siblings is
			// not a duplicate.
			dup, err := scanValueForDuplicateKey(dec)
			if err != nil || dup {
				return dup, err
			}
		}
		if _, err := dec.Token(); err != nil { // consume '}'
			return false, err
		}
	case '[':
		for dec.More() {
			dup, err := scanValueForDuplicateKey(dec)
			if err != nil || dup {
				return dup, err
			}
		}
		if _, err := dec.Token(); err != nil { // consume ']'
			return false, err
		}
	}
	return false, nil
}

func writeLimitsOutput(path string, data []byte, mode os.FileMode) (result error) {
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, checked.Close()) }()

	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, mode)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, file.Close()) }()
	if err = checked.VerifyFile(file); err != nil {
		return err
	}
	if err = file.Truncate(0); err != nil {
		return err
	}
	_, err = file.Write(data)
	return err
}
