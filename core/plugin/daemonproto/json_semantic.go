package daemonproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
)

// sameJSONValues ignores object key order while preserving exact JSON numbers.
// It accepts precisely one value per operand, never rounded float64 identities.
func sameJSONValues(left, right json.RawMessage) (bool, error) {
	var values [2]any
	for i, raw := range [2]json.RawMessage{left, right} {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&values[i]); err != nil {
			return false, err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return false, errors.New("expected one JSON value")
		}
	}
	return reflect.DeepEqual(values[0], values[1]), nil
}
