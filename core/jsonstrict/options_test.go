package jsonstrict

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestOpenEntryPointOptions(t *testing.T) {
	for _, project := range []bool{false, true} {
		name := "Object"
		if project {
			name = "Project"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name, raw string
				options   []Option
				rule      string
			}{
				{"depth_override", `{"raw":` + strings.Repeat("[", 300) + "0" + strings.Repeat("]", 300) + `}`, []Option{WithMaxDepth(10000)}, ""},
				{"depth_refusal", `{"raw":[[0]]}`, []Option{WithMaxDepth(1)}, "max_depth"},
				{"byte_refusal", `{"raw":0}`, []Option{WithMaxBytes(4)}, "size"},
				{"byte_override", `{"raw":"` + strings.Repeat("x", DefaultMaxBytes) + `"}`, []Option{WithMaxBytes(DefaultMaxBytes + 100)}, ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var err error
					raw := []byte(tc.raw)
					if project {
						var out struct {
							Raw json.RawMessage `json:"raw"`
						}
						err = Project(raw, &out, tc.options...)
					} else {
						_, err = Object(raw, []string{"raw"}, tc.options...)
					}
					if tc.rule == "" {
						if err != nil {
							t.Fatal(err)
						}
						return
					}
					var strict *Error
					if !errors.As(err, &strict) || strict.Rule != tc.rule {
						t.Fatalf("want %s, got %v", tc.rule, err)
					}
				})
			}
		})
	}
}

func TestOpenByteLimit(t *testing.T) {
	raw := bytes.Repeat([]byte(" "), (64<<20)+1)
	raw[0] = '0'
	for _, tc := range []struct {
		name   string
		length int
		rule   string
	}{
		{"at_limit", 64 << 20, ""},
		{"over_limit", (64 << 20) + 1, "size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(raw[:tc.length], WithMaxBytes(OpenMaxBytes), WithMaxDepth(CompatibleMaxDepth))
			if tc.rule == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var strict *Error
			if !errors.As(err, &strict) || strict.Rule != tc.rule {
				t.Fatalf("want %s, got %v", tc.rule, err)
			}
		})
	}
}
