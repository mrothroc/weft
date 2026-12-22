package dispatchoptions

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Core cannot import this package. Keep the public resolver and host limits
// aligned, including the serialized size after HTML escaping.
func TestPoolOptionsParity(t *testing.T) {
	for _, n := range []int{0, 1} {
		options := map[string]string{}
		for i := 0; i < 64+n; i++ {
			options[strconv.Itoa(i)] = ""
		}
		for _, m := range []map[string]string{
			options,
			{strings.Repeat("k", 128+n): ""},
			{"key": strings.Repeat("x", 16384+n)},
			{"key": strings.Repeat("<", 10921+n)},
			{"k": "", "K": ""},
			{"": ""},
		} {
			want := ValidateCaller(m)
			raw, err := json.Marshal(daemonproto.ResolvePoolOptionsParams{Version: 1, Mode: "push", ProviderOptions: m})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := daemonproto.DecodeResolvePoolOptionsParams(raw); (err == nil) != (want == nil) {
				t.Fatalf("host %v, resolver %v", want, err)
			}
		}
	}
}
