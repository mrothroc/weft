// Package runevidence owns the managed SDLC gates' production prerequisite.
package runevidence

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

type Payload struct {
	Version int     `json:"version"`
	Reason  string  `json:"reason"`
	Checks  []Check `json:"checks"`
}
type Check struct {
	Name   string `json:"name"`
	Result string `json:"result"`
}

// StrictDecode rejects duplicate/unknown keys, invalid UTF-8 and trailing values.
// The bounded token walk also catches nested duplicates before typed decoding.
func StrictDecode(raw []byte, dst any, options ...jsonstrict.Option) error {
	limits := append([]jsonstrict.Option{jsonstrict.WithMaxDepth(32)}, options...)
	if err := jsonstrict.Decode(raw, dst, limits...); err != nil {
		return err
	}
	return nonnullFields(raw, reflect.TypeOf(dst))
}

// Evidence structs preserve the existing non-null contract, including elements.
func nonnullFields(raw []byte, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		if fields == nil {
			return fmt.Errorf("JSON object cannot be null")
		}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "" {
				name = f.Name
			}
			if v, ok := fields[name]; ok {
				if err := nonnullFields(v, f.Type); err != nil {
					return err
				}
			}
		}
	case reflect.Slice:
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		for _, v := range items {
			if err := nonnullFields(v, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

func ParsePayload(raw []byte) (*Payload, error) {
	if len(raw) > gatecatalog.NoChangePayloadBytes {
		return nil, fmt.Errorf("no-change payload exceeds %d bytes", gatecatalog.NoChangePayloadBytes)
	}
	var p Payload
	if err := StrictDecode(raw, &p); err != nil {
		return nil, blockPayloadError(err)
	}
	if p.Version != gatecatalog.NoChangeVersion {
		return nil, fmt.Errorf("no-change version must be integer 1")
	}
	if err := boundedText("reason", p.Reason, gatecatalog.NoChangeReasonBytes); err != nil {
		return nil, err
	}
	if err := nonPlaceholderText("reason", p.Reason); err != nil {
		return nil, err
	}
	if len(p.Checks) < 1 || len(p.Checks) > gatecatalog.NoChangeChecksMax {
		return nil, fmt.Errorf("no-change checks must contain 1..%d entries", gatecatalog.NoChangeChecksMax)
	}
	seen := map[string]bool{}
	for _, c := range p.Checks {
		if err := boundedText("name", c.Name, gatecatalog.NoChangeNameBytes); err != nil {
			return nil, err
		}
		if err := nonPlaceholderText("name", c.Name); err != nil {
			return nil, err
		}
		if err := boundedText("result", c.Result, gatecatalog.NoChangeResultBytes); err != nil {
			return nil, err
		}
		if err := nonPlaceholderText("result", c.Result); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(c.Name)
		if seen[name] {
			return nil, fmt.Errorf("duplicate check name %q", name)
		}
		seen[name] = true
	}
	return &p, nil
}
func boundedText(field, text string, limit int) error {
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || len(text) > limit {
		return fmt.Errorf("%s must be nonblank UTF-8 text of at most %d bytes", field, limit)
	}
	return nil
}

// nonPlaceholderText rejects values that are syntactically nonblank but carry no
// evidence: trimmed and case-folded, the whole value must not name a known
// placeholder. Refusal names the field so the producer can fix it.
var placeholderValues = map[string]bool{
	"n/a": true, "na": true, "none": true, "null": true, "nil": true,
	"-": true, "--": true, "tbd": true, "todo": true, "unknown": true,
	"placeholder": true, "...": true, ".": true,
}

func nonPlaceholderText(field, text string) error {
	if placeholderValues[strings.ToLower(strings.TrimSpace(text))] {
		return fmt.Errorf("%s must not be a placeholder value", field)
	}
	return nil
}

// ParseArtifact inspects only the bounded suffix of final completed stdout.
// Structured producers can use the closed {"no_change": <payload>} object.
func ParseArtifact(artifact any) (*Payload, error) {
	p, _, err := parseArtifact(artifact)
	return p, err
}

// parseArtifact also reports whether the artifact attempted a no-change
// declaration. A malformed declaration beside committed work is a correctable
// contradiction finding, while the same error beside an unchanged tree remains
// a malformed-evidence refusal.
func parseArtifact(artifact any) (*Payload, bool, error) {
	if artifact == nil {
		return nil, false, nil
	}
	if output, ok := artifact.(string); ok {
		return parseOutput(output)
	}
	var raw []byte
	if value, ok := artifact.(json.RawMessage); ok {
		raw = value
	} else {
		var err error
		raw, err = json.Marshal(artifact)
		if err != nil {
			return nil, false, err
		}
	}
	declared := false
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) == nil {
		_, declared = keys["no_change"]
	}
	var object struct {
		NoChange json.RawMessage `json:"no_change"`
	}
	if err := StrictDecode(raw, &object); err != nil {
		return nil, declared, err
	}
	if len(object.NoChange) == 0 || string(object.NoChange) == "null" {
		return nil, true, fmt.Errorf("artifact requires non-null no_change payload")
	}
	p, err := ParsePayload(object.NoChange)
	return p, true, err
}
func parseOutput(output string) (*Payload, bool, error) {
	// Normalise CRLF for the parsed region only; a lone CR stays strict.
	output = strings.ReplaceAll(output, "\r\n", "\n")
	partialLine := false
	if len(output) > gatecatalog.NoChangeOutputWindowBytes {
		start := len(output) - gatecatalog.NoChangeOutputWindowBytes
		partialLine = output[start-1] != '\n'
		output = output[start:]
	}
	open, close := gatecatalog.NoChangeOpen, gatecatalog.NoChangeClose
	opens, closes, start, end := 0, 0, -1, -1
	// Match complete lines according to gatecatalog's marker contract.
	offset := 0
	for line := range strings.SplitAfterSeq(output, "\n") {
		if offset != 0 || !partialLine {
			switch strings.TrimSuffix(line, "\n") {
			case open:
				opens++
				start = offset
			case close:
				closes++
				end = offset
			}
		}
		offset += len(line)
	}
	if opens == 0 && closes == 0 {
		return nil, false, nil
	}
	if opens != 1 || closes != 1 {
		return nil, true, fmt.Errorf("no-change block must be complete and unique")
	}
	if end < start+len(open)+1 || strings.TrimSpace(output[end+len(close):]) != "" {
		return nil, true, fmt.Errorf("no-change block must use standalone lines at the end of stdout")
	}
	body := strings.TrimSuffix(output[start+len(open)+1:end], "\n")
	p, err := ParsePayload([]byte(body))
	return p, true, err
}
