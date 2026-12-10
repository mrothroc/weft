package entityservice

import (
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/entity"
)

// splitCSV splits a comma-separated string into its non-empty, trimmed
// components. An empty or whitespace-only input yields a nil slice, so
// callers can treat a missing filter and an empty filter identically.
func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// payloadString returns the string value at key from data, or "" if the
// key is absent. Returns apperrors.ErrInvalid if the key is present but
// the value is not a string.
func payloadString(data map[string]any, key string) (string, error) {
	v, ok := data[key]
	if !ok {
		return "", nil
	}
	if v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", errInvalidf("payload field %q: expected string, got %T", key, v)
	}
	return s, nil
}

// payloadStringPtr is like payloadString but returns a non-nil *string
// when the key is present (including the empty string), nil when absent.
// Use for partial-update payloads where "absent" and "present-with-empty"
// must be distinguished.
//
// An explicit JSON null is treated as the empty string (a pointer to ""),
// matching the existing UpdateProject/UpdateRelease/etc. partial-update
// convention where a non-nil pointer to "" clears the field.
func payloadStringPtr(data map[string]any, key string) (*string, error) {
	v, ok := data[key]
	if !ok {
		return nil, nil
	}
	if v == nil {
		empty := ""
		return &empty, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, errInvalidf("payload field %q: expected string, got %T", key, v)
	}
	return &s, nil
}

// payloadIntPtr returns *int for the key in data. Accepts int, int32, int64,
// float64 (JSON numbers are float64 by default). Returns nil when absent.
func payloadIntPtr(data map[string]any, key string) (*int, error) {
	v, ok := data[key]
	if !ok || v == nil {
		return nil, nil
	}
	switch n := v.(type) {
	case int:
		return &n, nil
	case int32:
		i := int(n)
		return &i, nil
	case int64:
		i := int(n)
		return &i, nil
	case float64:
		i := int(n)
		return &i, nil
	default:
		return nil, errInvalidf("payload field %q: expected number, got %T", key, v)
	}
}

// payloadInt returns the int value at key from data, defaulting to 0 when
// the key is absent.
func payloadInt(data map[string]any, key string) (int, error) {
	p, err := payloadIntPtr(data, key)
	if err != nil || p == nil {
		return 0, err
	}
	return *p, nil
}

// payloadFloat64Ptr returns *float64 for the key in data. Accepts float64,
// int, int32, int64. Returns nil when absent.
func payloadFloat64Ptr(data map[string]any, key string) (*float64, error) {
	v, ok := data[key]
	if !ok || v == nil {
		return nil, nil
	}
	switch n := v.(type) {
	case float64:
		return &n, nil
	case float32:
		f := float64(n)
		return &f, nil
	case int:
		f := float64(n)
		return &f, nil
	case int32:
		f := float64(n)
		return &f, nil
	case int64:
		f := float64(n)
		return &f, nil
	default:
		return nil, errInvalidf("payload field %q: expected number, got %T", key, v)
	}
}

// payloadFloat64 returns float64 value at key, 0 when absent.
func payloadFloat64(data map[string]any, key string) (float64, error) {
	p, err := payloadFloat64Ptr(data, key)
	if err != nil || p == nil {
		return 0, err
	}
	return *p, nil
}

// payloadBoolPtr returns *bool for the key in data. Returns nil when absent.
func payloadBoolPtr(data map[string]any, key string) (*bool, error) {
	v, ok := data[key]
	if !ok || v == nil {
		return nil, nil
	}
	b, ok := v.(bool)
	if !ok {
		return nil, errInvalidf("payload field %q: expected bool, got %T", key, v)
	}
	return &b, nil
}

// payloadBool returns the bool value at key, false when absent.
func payloadBool(data map[string]any, key string) (bool, error) {
	p, err := payloadBoolPtr(data, key)
	if err != nil || p == nil {
		return false, err
	}
	return *p, nil
}

// payloadStringSlice returns []string for the key in data. Accepts both
// []string directly and []any with all string elements. Returns nil when
// absent.
func payloadStringSlice(data map[string]any, key string) ([]string, error) {
	v, ok := data[key]
	if !ok || v == nil {
		return nil, nil
	}
	switch raw := v.(type) {
	case []string:
		out := make([]string, len(raw))
		copy(out, raw)
		return out, nil
	case []any:
		out := make([]string, 0, len(raw))
		for i, item := range raw {
			s, ok := item.(string)
			if !ok {
				return nil, errInvalidf("payload field %q[%d]: expected string, got %T", key, i, item)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, errInvalidf("payload field %q: expected []string, got %T", key, v)
	}
}

// payloadStringSlicePtr returns *[]string for the key in data, allowing
// the caller to distinguish "absent" from "explicitly empty". Returns nil
// when absent; returns a non-nil pointer to a (possibly empty) slice
// otherwise.
func payloadStringSlicePtr(data map[string]any, key string) (*[]string, error) {
	v, ok := data[key]
	if !ok {
		return nil, nil
	}
	if v == nil {
		empty := []string(nil)
		return &empty, nil
	}
	slice, err := payloadStringSlice(data, key)
	if err != nil {
		return nil, err
	}
	return &slice, nil
}

// payloadTimePtr returns *time.Time for the key in data. Accepts string
// (parsed as RFC3339Nano then RFC3339), time.Time directly. Returns nil
// when absent.
func payloadTimePtr(data map[string]any, key string) (*time.Time, error) {
	v, ok := data[key]
	if !ok || v == nil {
		return nil, nil
	}
	switch t := v.(type) {
	case time.Time:
		out := t
		return &out, nil
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, t)
		if err != nil {
			parsed2, err2 := time.Parse(time.RFC3339, t)
			if err2 != nil {
				return nil, errInvalidf("payload field %q: expected RFC3339 time, got %q (%v)", key, t, err)
			}
			parsed = parsed2
		}
		return &parsed, nil
	default:
		return nil, errInvalidf("payload field %q: expected time, got %T", key, v)
	}
}

// payloadDoubleTimePtr returns **time.Time for partial-update fields
// where "absent" (nil), "explicit clear" (non-nil pointer to nil), and
// "explicit set" (non-nil pointer to value) must all be distinguishable.
// model.UpdateEpic/UpdateJourney use this convention for DueDate.
func payloadDoubleTimePtr(data map[string]any, key string) (**time.Time, error) {
	v, ok := data[key]
	if !ok {
		return nil, nil
	}
	if v == nil {
		var clear *time.Time
		return &clear, nil
	}
	t, err := payloadTimePtr(data, key)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// timeToAny returns the time as a string in RFC3339Nano format for
// inclusion in entity.Record.Data. Returns nil when t is zero.
func timeToAny(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	// timefmt-format-allow: value serialized into entity.Record.Data payload map (API representation), parsed back via payloadTimePtr; never a lexically ordered SQLite column
	return t.UTC().Format(time.RFC3339Nano)
}

// timePtrToAny is like timeToAny but accepts a nil pointer.
func timePtrToAny(t *time.Time) any {
	if t == nil {
		return nil
	}
	return timeToAny(*t)
}

// filterEqString returns the string value of the (eq) predicate on field
// from f.Predicates, or "" when no such predicate exists. Returns
// apperrors.ErrInvalid if the field is present with a non-eq op or a
// non-string value (the weft-local typed filters only support equality
// on these scalar fields).
func filterEqString(f entity.Filter, field string) (string, error) {
	for _, p := range f.Predicates {
		if p.Field != field {
			continue
		}
		if p.Op != entity.OpEqual {
			return "", errInvalidf("filter on field %q: only 'eq' is supported, got %q", field, p.Op)
		}
		if p.Value == nil {
			return "", nil
		}
		s, ok := p.Value.(string)
		if !ok {
			return "", errInvalidf("filter on field %q: expected string, got %T", field, p.Value)
		}
		return s, nil
	}
	return "", nil
}

// filterEqBool returns the bool value of the (eq) predicate on field,
// false when absent. ErrInvalid for non-eq op or non-bool value.
func filterEqBool(f entity.Filter, field string) (bool, error) {
	for _, p := range f.Predicates {
		if p.Field != field {
			continue
		}
		if p.Op != entity.OpEqual {
			return false, errInvalidf("filter on field %q: only 'eq' is supported, got %q", field, p.Op)
		}
		if p.Value == nil {
			return false, nil
		}
		b, ok := p.Value.(bool)
		if !ok {
			return false, errInvalidf("filter on field %q: expected bool, got %T", field, p.Value)
		}
		return b, nil
	}
	return false, nil
}

// filterBeforeTime returns the time value of the (before) predicate on
// field, or nil when absent. ErrInvalid for non-before op or non-time
// value.
func filterBeforeTime(f entity.Filter, field string) (*time.Time, error) {
	for _, p := range f.Predicates {
		if p.Field != field {
			continue
		}
		if p.Op != entity.OpBefore {
			return nil, errInvalidf("filter on field %q: only 'before' is supported, got %q", field, p.Op)
		}
		switch v := p.Value.(type) {
		case time.Time:
			return &v, nil
		case string:
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				t2, err2 := time.Parse(time.RFC3339, v)
				if err2 != nil {
					return nil, errInvalidf("filter on field %q: expected RFC3339 time, got %q", field, v)
				}
				t = t2
			}
			return &t, nil
		default:
			return nil, errInvalidf("filter on field %q: expected time, got %T", field, p.Value)
		}
	}
	return nil, nil
}

// pageOffset parses the opaque Page.Cursor as a non-negative integer
// offset for stores that paginate via offset semantics (sqlite). Empty
// cursor yields 0. A non-empty cursor that does not parse as a
// non-negative integer returns apperrors.ErrInvalid so callers see a
// deterministic error rather than a silently dropped page.
func pageOffset(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, errInvalidf("malformed page cursor %q (expected non-negative integer)", cursor)
	}
	return n, nil
}

// validateFilterFields rejects predicates whose Field is not in allowed.
// Use after extracting the known fields with filterEqString to fail loud
// on unknown filter keys rather than silently dropping them.
func validateFilterFields(f entity.Filter, allowed map[string]bool) error {
	for _, p := range f.Predicates {
		if !allowed[p.Field] {
			return errInvalidf("filter field %q is not supported", p.Field)
		}
	}
	return nil
}
