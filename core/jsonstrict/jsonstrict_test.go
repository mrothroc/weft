package jsonstrict

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type leaf struct {
	Allowed bool `json:"allowed"`
}
type payload struct {
	Allowed  bool            `json:"allowed"`
	Children []leaf          `json:"children,omitempty"`
	Map      map[string]leaf `json:"map,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
	Any      any             `json:"any,omitempty"`
	Count    int             `json:"count,string,omitempty"`
	Time     time.Time       `json:"time,omitempty"`
}

func TestDecodeRules(t *testing.T) {
	cases := []struct {
		name, raw string
		valid     bool
	}{
		{"valid", `{"allowed":true,"children":[{"allowed":false}],"map":{"x":{"allowed":true}},"count":"2","time":"2026-01-01T00:00:00Z"}`, true},
		{"exact_duplicate", `{"allowed":false,"allowed":true}`, false},
		{"fold_duplicate", `{"allowed":false,"ALLOWED":true}`, false},
		{"escaped_duplicate", `{"allowed":false,"\u0061llowed":true}`, false},
		{"unicode_kelvin", `{"raw":{"K":false,"K":true}}`, false},
		{"unicode_long_s", `{"raw":{"S":false,"ſ":true}}`, false},
		{"nested_array", `{"children":[{"allowed":false,"ALLOWED":true}]}`, false},
		{"nested_map", `{"map":{"x":{"allowed":false,"ALLOWED":true}}}`, false},
		{"raw_collision", `{"raw":{"x":[{"a":false,"A":true}]}}`, false},
		{"interface_collision", `{"any":{"x":[{"a":false,"A":true}]}}`, false},
		{"wrong_case", `{"Allowed":true}`, false},
		{"nested_wrong_case", `{"map":{"x":{"Allowed":true}}}`, false},
		{"unknown", `{"unexpected":true}`, false},
		{"trailing", `{"allowed":true} {}`, false},
		{"empty", ``, false},
		{"null", `null`, true},
		{"optional_null", `{"children":null,"map":null,"raw":null,"any":null}`, true},
		{"independent_objects", `{"raw":[{"a":1},{"A":2}]}`, true},
		{"opaque_string", `{"any":"{\"a\":1,\"A\":2}"}`, true},
		{"invalid_utf8", "{\"any\":\"\xff\"}", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var p payload
			err := Decode([]byte(c.raw), &p)
			if (err == nil) != c.valid {
				t.Fatalf("Decode error=%v, valid=%v", err, c.valid)
			}
			if err != nil {
				var e *Error
				if !errors.As(err, &e) {
					t.Fatalf("untyped error: %T", err)
				}
			}
		})
	}
}

type promoted struct {
	Name string `json:"name"`
}
type embedded struct {
	promoted
	Hidden  string `json:"-"`
	Dash    string `json:"-,omitempty"` //nolint:staticcheck // SA5008: intentionally test the standard library's dash-with-options distinction.
	GoName  string
	Ignored string `json:"ignored,omitempty"`
}
type left struct{ Same string }
type right struct{ Same string }
type ambiguous struct {
	left
	right
}
type custom struct {
	Allowed bool `json:"allowed"`
}

func (c *custom) UnmarshalJSON(raw []byte) error {
	type wire custom
	return json.Unmarshal(raw, (*wire)(c))
}

func TestDestinationShapes(t *testing.T) {
	cases := []struct {
		name, raw string
		dst       func() any
		valid     bool
	}{
		{"promoted", `{"name":"n","-":"dash","GoName":"g","ignored":"i"}`, func() any { return new(embedded) }, true},
		{"ignored", `{"Hidden":"secret"}`, func() any { return new(embedded) }, false},
		{"go_field_case", `{"goname":"g"}`, func() any { return new(embedded) }, false},
		{"ambiguous", `{"Same":"g"}`, func() any { return new(ambiguous) }, false},
		{"custom_object", `{"Allowed":true}`, func() any { return new(custom) }, false},
		{"custom_valid", `{"allowed":true}`, func() any { return new(custom) }, true},
		{"array", `[{"Allowed":true}]`, func() any { return new([1]leaf) }, false},
		{"map_integer_keys", `{"1":true}`, func() any { return new(map[int]bool) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := Decode([]byte(c.raw), c.dst()); (err == nil) != c.valid {
				t.Fatalf("error=%v, valid=%v", err, c.valid)
			}
		})
	}
}

func TestFreshDestinationAndFailureAtomicity(t *testing.T) {
	p := payload{Allowed: true, Any: &leaf{}}
	if err := Decode([]byte(`{"any":{"unrestricted":true}}`), &p); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Any.(map[string]any); !ok {
		t.Fatalf("preloaded interface influenced decode: %T", p.Any)
	}
	p.Allowed = true
	if err := Decode([]byte(`{"allowed":false,"unknown":true}`), &p); err == nil || !p.Allowed {
		t.Fatal("failed decode changed destination")
	}
}
func TestValidateAndDepth(t *testing.T) {
	if err := Validate([]byte(`{"a":{"A":1,"a":2}}`)); err == nil {
		t.Fatal("nested collision accepted")
	}
	if err := Validate([]byte(`[[[]]]`), WithMaxDepth(1)); err == nil {
		t.Fatal("depth accepted")
	}
	if err := Validate([]byte(`{"free":1}`)); err != nil {
		t.Fatal(err)
	}
}

type taggedEmbedded struct {
	promoted `json:"nested"`
	Optional string `json:"optional,omitzero"`
}
type shadow struct {
	promoted
	Name string `json:"name"`
}
type recursive struct {
	*recursive
	Value string     `json:"value"`
	Next  *recursive `json:"next"`
}
type NamedKey string

func (k *NamedKey) UnmarshalText(raw []byte) error { *k = NamedKey(raw); return nil }
func TestEmbeddingAndMapEdges(t *testing.T) {
	seeded := &recursive{recursive: &recursive{Value: "stale"}}
	cases := []struct {
		raw   string
		out   any
		valid bool
	}{
		{`{"nested":{"name":"x"},"optional":"yes"}`, new(taggedEmbedded), true},
		{`{"name":"x"}`, new(taggedEmbedded), false},
		{`{"name":"x"}`, new(shadow), true},
		{`{"value":"x","next":{"value":"y"}}`, seeded, true},
		{`{"value":"x","next":{"Value":"y"}}`, new(recursive), false},
		{`{"a":true}`, new(map[NamedKey]bool), false},
	}
	for _, c := range cases {
		if err := Decode([]byte(c.raw), c.out); (err == nil) != c.valid {
			t.Fatalf("%s: %v", c.raw, err)
		}
	}
	if seeded.recursive != nil {
		t.Fatal("fresh decoding retained stale anonymous pointer")
	}
}
func BenchmarkDecodeWorkerLike(b *testing.B) {
	raw := []byte(`{"allowed":true,"map":{"binding":{"allowed":false}}}`)
	for b.Loop() {
		var p payload
		if err := Decode(raw, &p); err != nil {
			b.Fatal(err)
		}
	}
}

func TestValidateSingleValue(t *testing.T) {
	for _, raw := range []string{`{} {}`, `null true`, `1 []`} {
		if err := Validate([]byte(raw)); err == nil {
			t.Fatalf("trailing value accepted: %s", raw)
		}
	}
	if err := Validate([]byte(`{} `)); err != nil {
		t.Fatal(err)
	}
}
