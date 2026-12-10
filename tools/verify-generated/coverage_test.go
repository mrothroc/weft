package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCoverageUnionPreservesPatternsAndLiteralRegions(t *testing.T) {
	whole := []byte("generate-one\x00outputs/*\x00generate-two\x00outputs/*\x00generate-two\x00whole.txt\x00")
	got, producers, err := parseCoverage(whole, []byte(`["docs/z.md","docs/[literal].md","docs/z.md"]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{":(literal)docs/[literal].md", ":(literal)docs/z.md", "outputs/*", "whole.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selection=%q want=%q", got, want)
	}
	if strings.Join(producers, ",") != "generate-one,generate-two" {
		t.Fatalf("producers=%v", producers)
	}
}

func TestCoverageRejectsDegenerateOrMalformedPopulation(t *testing.T) {
	for _, arm := range []struct{ name, whole, regions string }{
		{"no whole files", "", `["docs/a.md"]`},
		{"no regions", "generate-one\x00out\x00", `[]`},
		{"null regions", "generate-one\x00out\x00", `null`},
		{"broken json", "generate-one\x00out\x00", `[`},
		{"trailing json", "generate-one\x00out\x00", `["docs/a.md"] []`},
		{"broken pairs", "generate-one\x00out", `["docs/a.md"]`},
		{"empty output", "generate-one\x00\x00", `["docs/a.md"]`},
		{"bad producer", "arbitrary\x00out\x00", `["docs/a.md"]`},
		{"escaping output", "generate-one\x00../out\x00", `["docs/a.md"]`},
		{"absolute output", "generate-one\x00/out\x00", `["docs/a.md"]`},
		{"magic output", "generate-one\x00:(exclude)*\x00", `["docs/a.md"]`},
		{"escaping region", "generate-one\x00out\x00", `["../a.md"]`},
	} {
		t.Run(arm.name, func(t *testing.T) {
			if _, _, err := parseCoverage([]byte(arm.whole), []byte(arm.regions)); err == nil {
				t.Fatal("invalid coverage accepted")
			}
		})
	}
}

func TestRegisteredEntryAndQueryFailure(t *testing.T) {
	for _, arm := range []string{"current", "relative-tool", "edited", "query-failure", "malformed-regions", "empty-registration", "unknown-producer"} {
		t.Run(arm, func(t *testing.T) {
			root := fixture(t)
			write(t, root, "docs/a.md", "region\n")
			tool := filepath.Join(t.TempDir(), "registry-tool")
			script := "#!/bin/sh\nprintf '%s\\n' '[\"docs/a.md\"]'\n"
			if arm == "malformed-regions" {
				script = "#!/bin/sh\nprintf 'not json'\n"
			}
			if err := os.WriteFile(tool, []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			if arm == "relative-tool" {
				cwd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				tool, err = filepath.Rel(cwd, tool)
				if err != nil {
					t.Fatal(err)
				}
			}
			recipe := "\t@printf 'generate-copy\\0artifact.txt\\0'\n"
			if arm == "query-failure" {
				recipe = "\t@exit 7\n"
			}
			if arm == "empty-registration" {
				recipe = "\t@true\n"
			}
			if arm == "unknown-producer" {
				recipe = "\t@$(MAKE) -n generate-does-not-exist >/dev/null\n"
			}
			write(t, root, "Makefile", "generate:\n\tcp source.txt artifact.txt\nprint-generated-whole-file-outputs:\n"+recipe)
			gitTest(t, root, "add", "-A")
			gitTest(t, root, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "coverage baseline")
			if arm == "edited" {
				write(t, root, "artifact.txt", "operator edit\n")
			}
			var out bytes.Buffer
			rc := entry(context.Background(), []string{"--registered", root, tool}, &out)
			want := 2
			if arm == "current" || arm == "relative-tool" {
				want = 0
			}
			if arm == "edited" {
				want = 1
			}
			if rc != want {
				t.Fatalf("rc=%d want=%d: %s", rc, want, out.String())
			}
			if arm == "edited" && !strings.Contains(out.String(), "WORKTREE_GENERATED_MISMATCH") {
				t.Fatal(out.String())
			}
			if want == 2 && (!strings.Contains(out.String(), "could not evaluate coverage") || strings.Contains(out.String(), "verify-generated: OK")) {
				t.Fatal(out.String())
			}
		})
	}
}
func TestSnapshotCoverageDisagreementRefusesBeforeGeneration(t *testing.T) {
	root := fixture(t)
	ran := false
	rc, out := check(t, root, []string{"artifact.txt"}, options{
		coverage: func(context.Context, string) ([]string, error) { return []string{"other.txt"}, nil },
		runner:   func(context.Context, string, []string) ([]byte, error) { ran = true; return nil, nil },
	})
	if rc != 2 || ran || !strings.Contains(out, "coverage changed during snapshot") {
		t.Fatalf("rc=%d generated=%t: %s", rc, ran, out)
	}
}
