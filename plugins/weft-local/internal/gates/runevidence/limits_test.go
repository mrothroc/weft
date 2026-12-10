package runevidence

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
)

func TestClosedEvidenceLimits(t *testing.T) {
	for _, tc := range []struct {
		name, raw, rule string
		dst             any
	}{
		{"bytes", `{"version":1,"reason":"` + strings.Repeat("x", 5<<20) + `","checks":[]}`, "size", new(Payload)},
		{"depth", `{"nested":` + strings.Repeat("[", 35) + "true" + strings.Repeat("]", 35) + `}`, "max_depth", new(map[string]json.RawMessage)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := StrictDecode([]byte(tc.raw), tc.dst)
			var strict *jsonstrict.Error
			if !errors.As(err, &strict) || strict.Rule != tc.rule {
				t.Fatalf("closed evidence must retain %s refusal: %v", tc.rule, err)
			}
		})
	}
}
