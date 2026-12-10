package redaction

import (
	"reflect"
	"strconv"
	"time"
	"wefthq.dev/weft/core/timefmt"
)

const GeneratedOutputDiagnostic = "Generated worker metadata conflicts with the credential inventory; startup or update refused."

// UnsafeGeneratedOutputError describes a collision without exposing the value.
type UnsafeGeneratedOutputError struct{ Reason string }

func (*UnsafeGeneratedOutputError) Error() string     { return GeneratedOutputDiagnostic }
func (*UnsafeGeneratedOutputError) ErrorKind() string { return "unsafe_generated_output" }

// ValidateGenerated bounds every call to the shared matcher, including hostile
// repeated fields. Overlap by M-1 catches literals crossing a window boundary.
// Stop on the first collision; never allocate whole-field occurrence intervals.
func ValidateGenerated(m *Matcher, values ...string) error {
	if m == nil {
		return nil
	}
	longest := 0
	for _, s := range m.tokenSecrets {
		longest = max(longest, len(s))
	}
	for _, s := range m.secrets {
		if len(s) > longest {
			longest = len(s)
		}
	}
	const stride = 1024
	for _, value := range values {
		for start := 0; start < len(value); start += stride {
			end := start + stride + longest - 1
			if end > len(value) {
				end = len(value)
			}
			edges := tokenEdges{
				left:  start == 0 || tokenSeparator(value[start-1]),
				right: end == len(value) || tokenSeparator(value[end]),
			}
			if intervals, _ := m.intervals([]byte(value[start:end]), nil, edges, false); len(intervals) != 0 {
				return &UnsafeGeneratedOutputError{Reason: "literal_collision"}
			}
			if end == len(value) {
				break
			}
		}
	}
	return nil
}

// ValidateMetadata checks original closed-record fields before JSON escaping or
// allocation; callers must also validate their final exact serialization.
func ValidateMetadata(m *Matcher, value any) error {
	fields, err := metadataFields(reflect.ValueOf(value), 0, nil)
	if err != nil {
		return err
	}
	return ValidateGenerated(m, fields...)
}

// MetadataValues inventories original fields before serialization for startup
// admission. Runtime updates use ValidateMetadata's bounded scanner instead.
func MetadataValues(value any) ([]string, error) {
	return metadataFields(reflect.ValueOf(value), 0, nil)
}
func metadataFields(v reflect.Value, depth int, fields []string) ([]string, error) {
	if !v.IsValid() {
		return fields, nil
	}
	if depth > 32 {
		return nil, &UnsafeGeneratedOutputError{Reason: "metadata_limit"}
	}
	if v.CanInterface() {
		if t, ok := v.Interface().(time.Time); ok {
			return append(fields, timefmt.Format(t)), nil
		}
	}
	switch v.Kind() {
	case reflect.String:
		fields = append(fields, v.String())
	case reflect.Interface, reflect.Pointer:
		if !v.IsNil() {
			return metadataFields(v.Elem(), depth+1, fields)
		}
	case reflect.Struct:
		for n := 0; n < v.NumField(); n++ {
			if v.Type().Field(n).IsExported() {
				var err error
				fields, err = metadataFields(v.Field(n), depth+1, fields)
				if err != nil {
					return nil, err
				}
			}
		}
	case reflect.Slice, reflect.Array:
		for n := 0; n < v.Len(); n++ {
			var err error
			fields, err = metadataFields(v.Index(n), depth+1, fields)
			if err != nil {
				return nil, err
			}
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		fields = append(fields, strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		fields = append(fields, strconv.FormatUint(v.Uint(), 10))
	case reflect.Bool:
		fields = append(fields, strconv.FormatBool(v.Bool()))
	default:
		return nil, &UnsafeGeneratedOutputError{Reason: "metadata_shape"}
	}
	return fields, nil
}
