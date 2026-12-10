package pluginadapter

import (
	"encoding/json"
	"time"
)

// marshalBodyWithExpectedUpdatedAt hand-serializes value into a JSON object
// that preserves the OpenAPI/BFF body shape while also carrying expected as an
// explicit expected_updated_at sibling field (which `json:"-"` on the model
// structs would otherwise hide).
//
// The "merge struct JSON with one extra field" pattern is implemented by
// marshaling value first, then splicing the extra field into the resulting
// object. This is the cheapest way to keep public model struct tags stable
// while widening the wire surface for the IPC bridge only.
func marshalBodyWithExpectedUpdatedAt(value any, expected *time.Time) (json.RawMessage, error) {
	base, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if expected == nil {
		return base, nil
	}
	// Decode -> splice -> re-encode. We deliberately work with a generic
	// map here (instead of an anonymous struct embedding a concrete model)
	// so any future field added to the update body flows through without
	// touching this helper.
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(base, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	// timefmt-format-allow: OCC token spliced into the IPC JSON body; parsed back via timefmt.Parse and the SQL comparison binds timefmt.Format(expected), never lexically ordered
	stamp, err := json.Marshal(expected.Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	obj["expected_updated_at"] = stamp
	return json.Marshal(obj)
}
