// Package jsonstrict validates JSON before decoding it into a complete owned type.
package jsonstrict

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Error identifies a refused strict-json-v1 payload without including values.
type Error struct {
	Rule   string
	Path   string
	Offset int64
	Cause  error
}

func (e *Error) Error() string {
	return fmt.Sprintf("strict-json-v1 upgrade required: %s at %s (byte %d)", e.Rule, e.Path, e.Offset)
}
func (e *Error) Unwrap() error { return e.Cause }
func refusal(rule, path string, offset int64, cause error) error {
	return &Error{Rule: rule, Path: path, Offset: offset, Cause: cause}
}

// jsonPath stores only local segments; successful traversal never renders a
// full path. Siblings reuse the backing stack after recursive calls return.
type jsonPath []string

func (p jsonPath) String() string { return "$" + strings.Join(p, "") }

// DefaultMaxBytes bounds input before scanning or parsing.
const DefaultMaxBytes = 4 << 20

// DefaultMaxDepth bounds nesting, counting the root at depth zero.
const DefaultMaxDepth = 256

// OpenMaxBytes is the finite byte limit for open JSON boundaries.
const OpenMaxBytes = 64 << 20

// CompatibleMaxDepth preserves the encoding/json limit for open JSON values.
const CompatibleMaxDepth = 10000

type settings struct{ maxDepth, maxBytes int }

// Option controls bounded structural validation.
type Option func(*settings)

// WithMaxDepth sets the maximum nesting depth, including open JSON values.
func WithMaxDepth(depth int) Option { return func(s *settings) { s.maxDepth = depth } }

// WithMaxBytes sets the maximum input length in bytes, including whitespace.
func WithMaxBytes(size int) Option { return func(s *settings) { s.maxBytes = size } }

// Validate checks exactly one value and rejects colliding keys in every object.
func Validate(raw []byte, options ...Option) error {
	s := settings{maxDepth: DefaultMaxDepth, maxBytes: DefaultMaxBytes}
	for _, o := range options {
		o(&s)
	}
	if len(raw) > s.maxBytes {
		return refusal("size", "$", 0, nil)
	}
	if !utf8.Valid(raw) {
		return refusal("invalid_utf8", "$", 0, nil)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := walk(d, 0, s.maxDepth, nil); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return refusal("single_value", "$", d.InputOffset(), err)
	}
	return nil
}
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		best := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < best {
				best = next
			}
		}
		return best
	}, s)
}
func walk(d *json.Decoder, depth, limit int, path jsonPath) error {
	if depth > limit {
		return refusal("max_depth", path.String(), d.InputOffset(), nil)
	}
	token, err := d.Token()
	if err != nil {
		return refusal("syntax", path.String(), d.InputOffset(), err)
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]string{}
		for d.More() {
			token, err := d.Token()
			if err != nil {
				return refusal("syntax", path.String(), d.InputOffset(), err)
			}
			key, ok := token.(string)
			if !ok {
				return refusal("syntax", path.String(), d.InputOffset(), nil)
			}
			canonical := fold(key)
			if previous, ok := seen[canonical]; ok {
				rule := "fold_duplicate"
				if previous == key {
					rule = "exact_duplicate"
				}
				return refusal(rule, path.String(), d.InputOffset(), nil)
			}
			seen[canonical] = key
			if err := walk(d, depth+1, limit, append(path, "."+key)); err != nil {
				return err
			}
		}
	case '[':
		for i := 0; d.More(); i++ {
			if err := walk(d, depth+1, limit, append(path, "["+strconv.Itoa(i)+"]")); err != nil {
				return err
			}
		}
	default:
		return refusal("syntax", path.String(), d.InputOffset(), nil)
	}
	if _, err := d.Token(); err != nil {
		return refusal("syntax", path.String(), d.InputOffset(), err)
	}
	return nil
}

// Decode validates the full destination schema and assigns only on success.
func Decode(raw []byte, out any, options ...Option) error {
	if err := Validate(raw, options...); err != nil {
		return err
	}
	v := reflect.ValueOf(out)
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() {
		return refusal("destination", "$", 0, nil)
	}
	// Parse the schema view once. Children share this representation instead
	// of repeatedly copying each remaining subtree into RawMessage values.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return refusal("conversion", "$", 0, err)
	}
	if err := shape(parsed, v.Type().Elem(), nil); err != nil {
		return err
	}
	fresh := reflect.New(v.Type().Elem())
	if err := json.Unmarshal(raw, fresh.Interface()); err != nil {
		return refusal("conversion", "$", 0, err)
	}
	v.Elem().Set(fresh.Elem())
	return nil
}

var rawType = reflect.TypeFor[json.RawMessage]()
var jsonDecoderType = reflect.TypeFor[json.Unmarshaler]()
var textKeyType = reflect.TypeFor[interface{ UnmarshalText([]byte) error }]()

func shape(value any, t reflect.Type, path jsonPath) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == rawType {
		return nil
	}
	// Non-struct custom representations require an explicit complete wire DTO.
	if t.Kind() != reflect.Struct && (reflect.PointerTo(t).Implements(jsonDecoderType) || reflect.PointerTo(t).Implements(textKeyType)) {
		return refusal("custom_representation", path.String(), 0, nil)
	}
	if value == nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		values, ok := value.(map[string]any)
		if !ok {
			if _, array := value.([]any); array && (reflect.PointerTo(t).Implements(jsonDecoderType) || reflect.PointerTo(t).Implements(textKeyType)) {
				return refusal("custom_representation", path.String(), 0, nil)
			}
			// Preserve scalar representations, e.g. time.Time strings.
			return nil
		}
		fields := fieldsFor(t)
		for key, child := range values {
			ft, ok := fields[key]
			if !ok {
				rule := "unknown_field"
				for name := range fields {
					if strings.EqualFold(name, key) {
						rule = "field_case"
						break
					}
				}
				return refusal(rule, append(path, "."+key).String(), 0, nil)
			}
			if err := shape(child, ft, append(path, "."+key)); err != nil {
				return err
			}
		}
	case reflect.Map:
		if t.Key().Kind() != reflect.String || reflect.PointerTo(t.Key()).Implements(textKeyType) {
			return refusal("map_key_type", path.String(), 0, nil)
		}
		values, ok := value.(map[string]any)
		if !ok {
			return nil
		} // Standard conversion reports a mismatched kind.
		for key, child := range values {
			if err := shape(child, t.Elem(), append(path, "."+key)); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		values, ok := value.([]any)
		if !ok {
			return nil
		} // Includes the standard []byte base64 scalar.
		for i, child := range values {
			if err := shape(child, t.Elem(), append(path, "["+strconv.Itoa(i)+"]")); err != nil {
				return err
			}
		}
	}
	return nil
}
