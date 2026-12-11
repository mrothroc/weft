package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestInjectJSON(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"doubleDash", []string{"--", "test", "-timeout=10m", "./pkg"}, []string{"--", "test", "-json", "-timeout=10m", "./pkg"}},
		{"bare", []string{"test", "-count=1", "./pkg"}, []string{"test", "-json", "-count=1", "./pkg"}},
		{"leadingGo", []string{"go", "test", "./pkg"}, []string{"go", "test", "-json", "./pkg"}},
		{"notTest", []string{"build", "./pkg"}, []string{"build", "./pkg"}},
		{"empty", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := injectJSON(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("injectJSON(%v) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("injectJSON(%v) = %v, want %v", tc.in, got, tc.want)
				}
			}
		})
	}
}

func TestStreamTimingsRendersAndRecords(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"start","Package":"wefthq.dev/weft/a/b"}`,
		`{"Action":"run","Package":"wefthq.dev/weft/a/b","Test":"TestX"}`,
		`{"Action":"output","Package":"wefthq.dev/weft/a/b","Test":"TestX","Output":"=== RUN   TestX\n"}`,
		`{"Action":"pass","Package":"wefthq.dev/weft/a/b","Test":"TestX","Elapsed":0.01}`,
		`{"Action":"output","Package":"wefthq.dev/weft/a/b","Output":"ok  \twefthq.dev/weft/a/b\t1.25s\n"}`,
		`{"Action":"pass","Package":"wefthq.dev/weft/a/b","Elapsed":1.25}`,
		"plain non-json go run error\n",
	}, "\n") + "\n"

	var timing, out bytes.Buffer
	if err := streamTimings(strings.NewReader(stream), &timing, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "=== RUN   TestX") {
		t.Fatalf("output text was not rendered: %q", out.String())
	}
	if !strings.Contains(out.String(), "ok  \twefthq.dev/weft/a/b\t1.25s") {
		t.Fatalf("package ok line was not rendered: %q", out.String())
	}
	if !strings.Contains(out.String(), "plain non-json go run error") {
		t.Fatalf("non-JSON line was not passed through: %q", out.String())
	}
	// Only the package-level pass event is recorded; the per-test pass is not.
	lines := strings.Split(strings.TrimSpace(timing.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("recorded %d lines, want 1: %q", len(lines), timing.String())
	}
	if !strings.Contains(lines[0], `"Package":"wefthq.dev/weft/a/b"`) || !strings.Contains(lines[0], `"Elapsed":1.25`) {
		t.Fatalf("recorded event is wrong: %q", lines[0])
	}
}

func TestStreamTimingsRecordsSkip(t *testing.T) {
	stream := `{"Action":"skip","Package":"wefthq.dev/weft/a/b","Elapsed":0}` + "\n"
	var timing, out bytes.Buffer
	if err := streamTimings(strings.NewReader(stream), &timing, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(timing.String(), `"Action":"skip"`) {
		t.Fatalf("skip event was not recorded: %q", timing.String())
	}
}
