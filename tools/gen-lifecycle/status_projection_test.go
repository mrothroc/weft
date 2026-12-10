package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusProjectionExcludesRouteStates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	dir := t.TempDir()
	input := filepath.Join(dir, "process.yaml")
	out := filepath.Join(dir, "status.go")
	schema := filepath.Join(dir, "status.yaml")
	embed := filepath.Join(dir, "workflow.go")
	raw := `process: {name: opaque}
initial: queued
states:
 - {name: queued}
 - {name: working}
 - {name: route_entry, status_projection: working}
 - {name: done, terminal: true, terminal_kind: success}
`
	if err := os.WriteFile(input, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run([]string{"--in", input, "--go-out", out, "--openapi-out", schema, "--embed-out", embed, "--package", "fixture"}); err != nil {
		t.Fatal(err)
	}
	embedded, err := os.ReadFile(embed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(embedded), "route_entry") || !strings.Contains(string(embedded), "status_projection") {
		t.Fatal("enum filtering removed the internal workflow route")
	}
	for _, path := range []string{out, schema} {
		bytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(bytes), "route_entry") || strings.Contains(string(bytes), "RouteEntry") {
			t.Fatalf("route widened public status enum: %s", bytes)
		}
		for _, status := range []string{"queued", "working", "done"} {
			if !strings.Contains(string(bytes), status) {
				t.Errorf("lost public status %s", status)
			}
		}
	}
}

func TestStatusProjectionValidation(t *testing.T) {
	for _, tc := range []struct{ name, states string }{
		{"missing", " - name: route_entry\n   status_projection:\n"},
		{"empty", " - {name: route_entry, status_projection: ''}\n"},
		{"unknown", " - {name: route_entry, status_projection: absent}\n"},
		{"route_target", " - {name: route_entry, status_projection: other_route}\n - {name: other_route, status_projection: queued}\n"},
		{"self_is_status", " - {name: route_entry, status_projection: route_entry}\n"},
		{"status_and_route", " - {name: queued, status_projection: done}\n"},
		{"wrong_type", " - {name: route_entry, status_projection: [queued]}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			dir := t.TempDir()
			input := filepath.Join(dir, "process.yaml")
			out := filepath.Join(dir, "status.go")
			raw := "process: {name: opaque}\ninitial: queued\nstates:\n - {name: queued}\n - {name: done, terminal: true, terminal_kind: success}\n" + tc.states
			if err := os.WriteFile(input, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			err := Run([]string{"--in", input, "--go-out", out, "--package", "fixture"})
			if err == nil {
				t.Fatalf("invalid projection accepted: %s", raw)
			}
			if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
				t.Fatalf("invalid projection produced output: %v", statErr)
			}
		})
	}
}
