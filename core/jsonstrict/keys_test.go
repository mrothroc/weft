package jsonstrict

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"
	"unicode"
)

type keyEmbedded struct {
	Promoted string `json:"promoted"`
}
type KeysCollisionLeft struct {
	Value string `json:"collision"`
}
type KeysCollisionRight struct {
	Value string `json:"collision"`
}
type keyUntagged struct{ Shared string }
type keyTagged struct {
	Renamed string `json:"Shared"`
}
type keyHiddenNumber int
type KeysNamedPointer *keyEmbedded
type keyLoop *keyLoop
type keyCycleA *keyCycleB
type keyCycleB *keyCycleA

func TestNamedPointerFieldParity(t *testing.T) {
	typ := reflect.StructOf([]reflect.StructField{{
		Name: "KeysNamedPointer", Type: reflect.TypeFor[KeysNamedPointer](), Anonymous: true,
	}})
	value := reflect.New(typ).Elem()
	value.Field(0).Set(reflect.ValueOf(KeysNamedPointer(&keyEmbedded{Promoted: "v"})))
	raw, err := json.Marshal(value.Interface())
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	var want []string
	for name := range object {
		want = append(want, name)
	}
	sort.Strings(want)
	if got := KeysOf(typ); !slices.Equal(got, want) {
		t.Errorf("KeysOf = %v, encoding/json emits %s with keys %v", got, raw, want)
	}
	for _, tc := range []struct {
		name   string
		decode func([]byte, any, ...Option) error
	}{{"Decode", Decode}, {"Project", Project}} {
		t.Run(tc.name, func(t *testing.T) {
			decoded := reflect.New(typ)
			if err := tc.decode(raw, decoded.Interface()); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded.Elem().Interface(), value.Interface()) {
				t.Fatalf("canonical encoding/json payload %s did not round-trip: got %#v", raw, decoded.Elem().Interface())
			}
		})
	}
}

func TestKeysOfPointerCycles(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  reflect.Type
	}{{"self", reflect.TypeFor[keyLoop]()}, {"mutual", reflect.TypeFor[keyCycleA]()}} {
		t.Run(tc.name, func(t *testing.T) {
			if os.Getenv("WEFT_JSONSTRICT_CYCLE_PROBE") == tc.name {
				defer func() {
					if got := recover(); got != "jsonstrict.KeysOf requires a struct type" {
						t.Fatalf("want nonstruct panic, got %v", got)
					}
				}()
				KeysOf(tc.typ)
				return
			}
			// A separate process bounds a regressed infinite loop without leaving
			// a spinning goroutine in the test suite.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestKeysOfPointerCycles$/^"+tc.name+"$")
			cmd.Env = append(os.Environ(), "WEFT_JSONSTRICT_CYCLE_PROBE="+tc.name)
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("KeysOf did not panic for %s pointer cycle before deadline", tc.name)
			}
			if err != nil {
				t.Fatalf("cycle probe failed: %v\n%s", err, output)
			}
		})
	}
}

func TestKeysOfTags(t *testing.T) {
	stringField := func(name string, tag reflect.StructTag) any {
		value := reflect.New(reflect.StructOf([]reflect.StructField{{
			Name: name, Type: reflect.TypeFor[string](), Tag: tag,
		}})).Elem()
		value.Field(0).SetString("v")
		return value.Interface()
	}
	for _, tc := range []struct {
		name  string
		value any
		want  []string
	}{
		{"ignored", struct {
			Skip string `json:"-"`
			Keep string `json:"keep"`
		}{"hidden", "v"}, []string{"keep"}},
		{"dash_option", stringField("Dash", `json:"-,omitempty"`), []string{"-"}},
		{"omitempty", struct {
			Optional string `json:"optional,omitempty"`
		}{"v"}, []string{"optional"}},
		{"string_option", struct {
			Count int `json:"count,string,omitempty"`
		}{3}, []string{"count"}},
		{"untagged", struct{ Exported string }{"v"}, []string{"Exported"}},
		{"unexported", reflect.Zero(reflect.StructOf([]reflect.StructField{
			{Name: "hidden", PkgPath: "wefthq.dev/weft/core/jsonstrict", Type: reflect.TypeFor[string](), Tag: `json:"hidden"`},
			{Name: "Public", Type: reflect.TypeFor[string](), Tag: `json:"public"`},
		})).Interface(), []string{"public"}},
		{"anonymous_unexported_struct", struct{ keyEmbedded }{keyEmbedded{"v"}}, []string{"promoted"}},
		{"anonymous_pointer", struct{ *keyEmbedded }{&keyEmbedded{"v"}}, []string{"promoted"}},
		{"anonymous_named_tag", struct {
			keyEmbedded `json:"nested"`
		}{keyEmbedded{"v"}}, []string{"nested"}},
		{"anonymous_unexported_scalar", struct {
			keyHiddenNumber
			Keep string `json:"keep"`
		}{1, "v"}, []string{"keep"}},
		{"shallow_dominates", struct {
			keyEmbedded
			Promoted string `json:"promoted"`
		}{keyEmbedded{"deep"}, "v"}, []string{"promoted"}},
		{"tagged_dominates", struct {
			keyUntagged
			keyTagged
		}{keyUntagged{"a"}, keyTagged{"v"}}, []string{"Shared"}},
		{"ambiguous_collision", reflect.Zero(reflect.StructOf([]reflect.StructField{
			{Name: "KeysCollisionLeft", Type: reflect.TypeFor[KeysCollisionLeft](), Anonymous: true},
			{Name: "KeysCollisionRight", Type: reflect.TypeFor[KeysCollisionRight](), Anonymous: true},
			{Name: "Keep", Type: reflect.TypeFor[string](), Tag: `json:"keep"`},
		})).Interface(), []string{"keep"}},
		{"direct_collision", reflect.Zero(reflect.StructOf([]reflect.StructField{
			{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
			{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
			{Name: "Keep", Type: reflect.TypeFor[string](), Tag: `json:"keep"`},
		})).Interface(), []string{"keep"}},
		{"reserved_tag_uses_identifier_prefix", stringField("Fallback", `json:"bad\\tag"`), []string{"bad"}},
		{"case_distinct_tags", struct {
			Lower string `json:"key"`
			Upper string `json:"KEY"`
		}{"a", "b"}, []string{"KEY", "key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := KeysOf(reflect.TypeOf(tc.value))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("KeysOf = %v, want %v", got, tc.want)
			}
			raw, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]json.RawMessage
			if err := json.Unmarshal(raw, &object); err != nil {
				t.Fatal(err)
			}
			var encoded []string
			for key := range object {
				encoded = append(encoded, key)
			}
			sort.Strings(encoded)
			if !slices.Equal(got, encoded) {
				t.Fatalf("KeysOf %v disagrees with encoding/json %v", got, encoded)
			}
		})
	}
}

func TestKeysOfOwnsSliceAndUnwrapsPointers(t *testing.T) {
	typ := reflect.TypeFor[**keyEmbedded]()
	first := KeysOf(typ)
	if len(first) != 1 {
		t.Fatalf("keys = %v", first)
	}
	first[0] = "corrupted"
	if got := KeysOf(typ); !slices.Equal(got, []string{"promoted"}) {
		t.Fatalf("caller changed cached keys: %v", got)
	}
}

func TestKeysOfTagNameParity(t *testing.T) {
	cases := []struct{ name, tag string }{
		{"empty", ""}, {"empty_option", ",omitempty"},
		{"ignored", "-"}, {"dash_comma", "-,"},
		{"tab", "bad\ttag"}, {"leading_tab", "\ttag"},
		{"double_quote", "bad\"tag"}, {"leading_quote", "\"tag"},
		{"backslash", "bad\\tag"}, {"leading_backslash", "\\tag"},
		{"apostrophe", "bad'tag"}, {"backtick", "bad`tag"},
		{"punctuation_before_reserved", "bad-name\\tag"},
		{"space_before_reserved", "bad name\"tag"},
		{"leading_space", " tag"}, {"trailing_space", "tag "}, {"space", " "},
		{"unicode_letters", "日本é"}, {"unicode_number", "Ⅷ"},
		{"combining_mark", "e\u0301"}, {"symbol", "★"}, {"emoji", "💡"},
		{"connector_punctuation", "a‿b"}, {"dash_punctuation", "a—b"},
		{"open_punctuation", "a「b"}, {"close_punctuation", "a」b"},
		{"initial_quote_punctuation", "a«b"}, {"final_quote_punctuation", "a»b"},
		{"other_punctuation", "a。b"},
		{"currency_symbol", "a€b"}, {"modifier_symbol", "a˘b"},
		{"math_symbol", "a∀b"}, {"invalid_utf8", "bad\xff\xfetag"},
	}
	for r := rune('!'); r <= '~'; r++ {
		if unicode.IsPunct(r) || unicode.IsSymbol(r) {
			cases = append(cases, struct{ name, tag string }{fmt.Sprintf("ascii_%04X", r), "a" + string(r) + "b"})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			typ := reflect.StructOf([]reflect.StructField{{
				Name: "Fallback", Type: reflect.TypeFor[string](),
				Tag: reflect.StructTag("json:" + strconv.Quote(tc.tag)),
			}})
			value := reflect.New(typ).Elem()
			value.Field(0).SetString("v")
			raw, err := json.Marshal(value.Interface())
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]json.RawMessage
			if err := json.Unmarshal(raw, &object); err != nil {
				t.Fatal(err)
			}
			var want []string
			for name := range object {
				want = append(want, name)
			}
			sort.Strings(want)
			if got := KeysOf(typ); !slices.Equal(got, want) {
				t.Fatalf("tag %q: KeysOf %q disagrees with encoding/json %q (payload %s)", tc.tag, got, want, raw)
			}
		})
	}
}

func TestKeysOfRequiresStruct(t *testing.T) {
	for _, typ := range []reflect.Type{nil, reflect.TypeFor[int](), reflect.TypeFor[[]string]()} {
		t.Run("invalid_"+typeName(typ), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("KeysOf must reject a nonstruct programmer error")
				}
			}()
			KeysOf(typ)
		})
	}
}

func typeName(t reflect.Type) string {
	if t == nil {
		return "nil"
	}
	return t.String()
}
