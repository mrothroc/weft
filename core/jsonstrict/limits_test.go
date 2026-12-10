package jsonstrict

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestSizeLimits(t *testing.T) {
	for _, decode := range []bool{false, true} {
		name := "Validate"
		if decode {
			name = "Decode"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name, raw string
				limit     int
				rule      string
			}{
				{"at_limit", `{}  `, 4, ""},
				{"over_limit", `{}   `, 4, "size"},
				{"before_syntax", `invalid`, 4, "size"},
				{"before_utf8", string([]byte{255, 255}), 1, "size"},
				{"zero_limit", `0`, 0, "size"},
				{"negative_limit", `0`, -1, "size"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var out any
					var err error
					if decode {
						err = Decode([]byte(tc.raw), &out, WithMaxBytes(tc.limit))
					} else {
						err = Validate([]byte(tc.raw), WithMaxBytes(tc.limit))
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

func TestDefaultLimits(t *testing.T) {
	raw := []byte(`"` + strings.Repeat("x", 4<<20) + `"`)
	for _, decode := range []bool{false, true} {
		var out any
		err := Validate(raw)
		if decode {
			err = Decode(raw, &out)
		}
		var strict *Error
		if !errors.As(err, &strict) || strict.Rule != "size" {
			t.Fatalf("default size (Decode=%v): %v", decode, err)
		}
	}
	if err := Validate([]byte(strings.Repeat("[", 257) + "0" + strings.Repeat("]", 257))); err == nil {
		t.Fatal("default depth exceeds 256")
	}
}

func TestOversizeAllocation(t *testing.T) {
	raw := []byte(`"` + strings.Repeat("x", 8<<20) + `"`)
	for _, decode := range []bool{false, true} {
		runtime.GC()
		var before, after runtime.MemStats
		var out any
		runtime.ReadMemStats(&before)
		var err error
		if decode {
			err = Decode(raw, &out, WithMaxBytes(1024))
		} else {
			err = Validate(raw, WithMaxBytes(1024))
		}
		runtime.ReadMemStats(&after)
		var strict *Error
		if !errors.As(err, &strict) || strict.Rule != "size" {
			t.Fatalf("Decode=%v: %v", decode, err)
		}
		allocated := after.TotalAlloc - before.TotalAlloc
		t.Logf("Decode=%v: allocated %d bytes refusing %d wire bytes", decode, allocated, len(raw))
		if allocated > 64<<10 {
			t.Fatalf("oversize input allocated %d bytes", allocated)
		}
	}
}

func TestMaximumDepthAllocation(t *testing.T) {
	raw := []byte(strings.Repeat(`{"`+strings.Repeat("k", 100)+`":`, DefaultMaxDepth) + `true` + strings.Repeat(`}`, DefaultMaxDepth))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := Validate(raw)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("maximum depth %d: allocated %d bytes for %d wire bytes", DefaultMaxDepth, allocated, len(raw))
	if allocated > 1<<20 {
		t.Fatalf("maximum-depth validation allocated %d bytes", allocated)
	}
	raw = append([]byte("["), append(raw, ']')...)
	var strict *Error
	if err := Validate(raw); !errors.As(err, &strict) || strict.Rule != "max_depth" {
		t.Fatalf("depth+1: %v", err)
	}
}
