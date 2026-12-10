package jsonstrict

import (
	"encoding/json"
	"reflect"
	"strings"
)

// Object validates an open object and refuses aliases of the named markers.
// Callers must decode each selected value into its complete owned type.
func Object(raw []byte, markers []string, options ...Option) (map[string]json.RawMessage, error) {
	if err := Validate(raw, options...); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, refusal("object", "$", 0, err)
	}
	exact := make(map[string]bool, len(markers))
	for _, marker := range markers {
		exact[marker] = true
	}
	for key := range fields {
		if exact[key] {
			continue
		}
		for _, marker := range markers {
			if key != marker && strings.EqualFold(key, marker) {
				return nil, refusal("field_case", "$."+key, 0, nil)
			}
		}
	}
	return fields, nil
}

// Project exact-selects known fields from an explicitly open object, then
// decodes the selected fields as a complete closed type. Never use it for a
// closed authority receipt: unknown fields are intentionally retained by owners.
func Project(raw []byte, out any, options ...Option) error {
	v := reflect.ValueOf(out)
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return refusal("destination", "$", 0, nil)
	}
	names := KeysOf(v.Elem().Type())
	object, err := Object(raw, names, options...)
	if err != nil {
		return err
	}
	// Append validated original value fragments directly. json.Marshal on a
	// map of RawMessages would compact opaque payload bytes during projection.
	data := make([]byte, 0, len(raw))
	data = append(data, '{')
	for _, name := range names {
		value, ok := object[name]
		if !ok {
			continue
		}
		if len(data) > 1 {
			data = append(data, ',')
		}
		key, err := json.Marshal(name)
		if err != nil {
			return err
		}
		data = append(data, key...)
		data = append(data, ':')
		data = append(data, value...)
	}
	data = append(data, '}')
	return Decode(data, out, options...)
}
