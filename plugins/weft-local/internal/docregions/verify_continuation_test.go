package docregions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestVerifyContinuesAfterScopedFindings(t *testing.T) {
	tests := []struct {
		name, body, code               string
		operational, missing, external bool
	}{
		{name: "orphan", body: regionText("orphan", "old"), code: "orphan_region"},
		{name: "dead_entry_existing_target", body: "# no matching region\n", code: "dead_entry"},
		{name: "dead_entry_missing_target", missing: true, code: "dead_entry"},
		{name: "target_mismatch", body: regionText("bad", "old"), code: "target_mismatch"},
		{name: "duplicate_id", body: regionText("bad", "old") + regionText("bad", "old"), code: "duplicate_id"},
		{name: "nested_region", body: "<!-- weft:generated id=bad -->\n<!-- weft:generated id=inner -->\n<!-- /weft:generated id=bad -->\n", code: "nested_region"},
		{name: "unmatched_close", body: regionText("bad", "old") + "<!-- /weft:generated id=x -->\n", code: "unmatched_close"},
		{name: "mismatched_id", body: regionText("bad", "old") + "<!-- weft:generated id=x -->\n<!-- /weft:generated id=y -->\n", code: "mismatched_id"},
		{name: "malformed_marker", body: regionText("bad", "old") + "<!-- weft:generated id=x-->\n", code: "malformed_marker"},
		{name: "unmatched_open", body: regionText("bad", "old") + "<!-- weft:generated id=x -->\n", code: "unmatched_open"},
		{name: "invalid_utf8", body: "\xff\n", code: "invalid_utf8", operational: true},
		{name: "mixed_newlines", body: "first\nsecond\r\n", code: "mixed_newlines", operational: true},
		{name: "document_unreadable", body: "tracked then removed\n", code: "document_unreadable", operational: true},
		{name: "symlink_escape", code: "symlink_escape", operational: true, external: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := newGitRepo(t)
			good := writeExecutable(t, root, "good.sh", "#!/bin/sh\ntouch good-ran\nprintf 'fresh\\n'\n")
			bad := writeExecutable(t, root, "bad.sh", "#!/bin/sh\ntouch bad-ran\nprintf 'fresh\\n'\n")
			original := regionText("good", "stale")
			writeFile(t, root, "docs/good.md", original, 0o644)
			gitAdd(t, root, "docs/good.md")
			if !tt.missing {
				if tt.external {
					outside := filepath.Join(t.TempDir(), "outside.md")
					if err := os.WriteFile(outside, []byte(regionText("bad", "old")), 0o644); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, filepath.Join(root, "docs/bad.md")); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFile(t, root, "docs/bad.md", tt.body, 0o644)
				}
				gitAdd(t, root, "docs/bad.md")
			}
			if tt.name == "document_unreadable" {
				if err := os.Remove(filepath.Join(root, "docs/bad.md")); err != nil {
					t.Fatal(err)
				}
			}
			target := "docs/bad.md"
			if tt.name == "target_mismatch" {
				target = "docs/declared.md"
				writeFile(t, root, target, "# no region\n", 0o644)
				gitAdd(t, root, target)
			}
			registry := fmt.Sprintf("version: 1\ngenerators:\n  good: {command: [%q], description: good, target: docs/good.md, timeout: 5s}\n", good)
			if tt.name != "orphan" {
				registry += fmt.Sprintf("  bad: {command: [%q], description: bad, target: %s, timeout: 5s}\n", bad, target)
			}
			writeRegistry(t, root, registry)
			report := Verify(context.Background(), root, Options{})
			wantExit := ExitPolicy
			if tt.operational {
				wantExit = ExitOperational
			}
			if report.ExitCode != wantExit || report.Current {
				t.Errorf("exit=%d current=%v, want %d false", report.ExitCode, report.Current, wantExit)
			}
			if !hasFinding(report.Findings, tt.code) {
				t.Errorf("missing %s: %v", tt.code, findingCodes(report))
			}
			if !hasFinding(report.Findings, "stale_region") {
				t.Errorf("missing stale_region for independent target; got %v", findingCodes(report))
			}
			if _, err := os.Stat(filepath.Join(root, "good-ran")); err != nil {
				t.Errorf("independent generator did not run: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "bad-ran")); !os.IsNotExist(err) {
				t.Errorf("unresolvable generator ran: %v", err)
			}
			if readFile(t, root, "docs/good.md") != original {
				t.Error("Verify changed target")
			}
			for _, f := range report.Findings {
				if f.Code == "stale_region" && f.ID != "good" {
					t.Errorf("compared excluded region %q", f.ID)
				}
			}
		})
	}
}

func TestVerifyAccumulatesGeneratorFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		paranoid, orphan bool
	}{
		{name: "failed", body: "exit 7\n", code: "generator_failed"},
		{name: "failed_with_coverage", body: "exit 7\n", code: "generator_failed", orphan: true},
		{name: "paranoid_second_failure", body: "if test -f \"$0.state\"; then exit 7; fi\ntouch \"$0.state\"\nprintf 'fresh\\n'\n", code: "generator_failed", paranoid: true},
		{name: "paranoid_nondeterminism", body: "if test -f \"$0.state\"; then printf 'second\\n'; else touch \"$0.state\"; printf 'first\\n'; fi\n", code: "nondeterministic_generator", paranoid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newGitRepo(t)
			registry := "version: 1\ngenerators:\n"
			for _, id := range []string{"a", "m", "z"} {
				body := tc.body
				if id == "m" {
					body = "printf 'fresh\\n'\n"
				}
				script := writeExecutable(t, root, id+".sh", "#!/bin/sh\n"+body)
				path := "docs/" + id + ".md"
				writeFile(t, root, path, regionText(id, "old"), 0o644)
				gitAdd(t, root, path)
				registry += fmt.Sprintf("  %s: {command: [%q], description: fixture, target: %s, timeout: 5s}\n", id, script, path)
			}
			if tc.orphan {
				writeFile(t, root, "docs/orphan.md", regionText("orphan", "old"), 0o644)
				gitAdd(t, root, "docs/orphan.md")
			}
			writeRegistry(t, root, registry)
			report := Verify(context.Background(), root, Options{Paranoid: tc.paranoid})
			got := map[string]string{}
			for _, f := range report.Findings {
				got[f.ID] = f.Code
			}
			want := map[string]string{"a": tc.code, "m": "stale_region", "z": tc.code}
			if tc.orphan {
				want["orphan"] = "orphan_region"
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("findings=%v, want %v", got, want)
			}
			wantExit := ExitOperational
			if tc.code == "nondeterministic_generator" {
				wantExit = ExitPolicy
			}
			if report.ExitCode != wantExit || report.Current {
				t.Errorf("exit=%d current=%v, want %d false", report.ExitCode, report.Current, wantExit)
			}
		})
	}
}

func TestSyncStillRejectsInconsistentCoverage(t *testing.T) {
	root := newGitRepo(t)
	script := writeExecutable(t, root, "gen.sh", "#!/bin/sh\ntouch generator-ran\nprintf 'fresh\\n'\n")
	original := regionText("good", "old") + regionText("orphan", "old")
	writeFile(t, root, "docs/a.md", original, 0o644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, fmt.Sprintf("version: 1\ngenerators:\n  good: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", script))
	renamed := false
	report := syncWithRename(context.Background(), root, Options{}, func(string, string) error { renamed = true; return fmt.Errorf("unexpected rename") })
	if report.ExitCode != ExitPolicy || report.Current || !hasFinding(report.Findings, "orphan_region") {
		t.Fatalf("report=%+v", report)
	}
	if renamed || len(report.Changed) != 0 || readFile(t, root, "docs/a.md") != original {
		t.Error("Sync attempted a write with inconsistent coverage")
	}
	if _, err := os.Stat(filepath.Join(root, "generator-ran")); !os.IsNotExist(err) {
		t.Errorf("Sync ran generator: %v", err)
	}
}

func findingCodes(report Report) []string {
	codes := make([]string, 0, len(report.Findings))
	for _, f := range report.Findings {
		codes = append(codes, f.Code)
	}
	return codes
}

func TestVerifyAbortsUnusableSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, registry, code string }{
		{"invalid_utf8", "\xff", "registry_invalid_utf8"},
		{"malformed", "version: [bad]\n", "malformed_registry"},
		{"discovery", "version: 1\ngenerators: {}\n", "git_discovery_failed"},
		{"missing", "", "registry_unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newGitRepo(t)
			if tc.registry != "" {
				writeRegistry(t, root, tc.registry)
			}
			if tc.name == "discovery" {
				if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
					t.Fatal(err)
				}
			}
			report := Verify(context.Background(), root, Options{})
			if report.Current || report.ExitCode != ExitOperational || !hasFinding(report.Findings, tc.code) {
				t.Fatalf("report=%+v", report)
			}
			for _, finding := range report.Findings {
				if finding.Code == tc.code && !strings.Contains(finding.Description, "no generators were run") {
					t.Errorf("missing inability: %+v", finding)
				}
			}
		})
	}
}

func TestVerificationUnknownFindingAborts(t *testing.T) {
	original := operationalFinding("future_scan_failure", "docs/a.md", "a", "unknown failure", "repair")
	if verificationFindingScope(original.Code) != verificationSnapshot {
		t.Fatal("unknown finding did not invalidate snapshot")
	}
	report := abortedVerification([]Finding{original})
	got := report.Findings[0]
	if report.Current || got.Code != original.Code || got.Severity != original.Severity || got.File != original.File || got.ID != original.ID || got.Recommendation != original.Recommendation {
		t.Fatalf("abort changed metadata: %+v", report)
	}
}

func TestVerifyCancellationStopsRemainingGenerators(t *testing.T) {
	root := newGitRepo(t)
	registry := "version: 1\ngenerators:\n"
	for _, id := range []string{"a", "z"} {
		body := "touch remaining-ran\nprintf 'fresh\\n'\n"
		if id == "a" {
			body = "touch started\nwhile :; do sleep 1; done\n"
		}
		script := writeExecutable(t, root, id+".sh", "#!/bin/sh\n"+body)
		path := "docs/" + id + ".md"
		writeFile(t, root, path, regionText(id, "old"), 0o644)
		gitAdd(t, root, path)
		registry += fmt.Sprintf("  %s: {command: [%q], description: fixture, target: %s, timeout: 10s}\n", id, script, path)
	}
	writeRegistry(t, root, registry)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Report, 1)
	go func() { done <- Verify(ctx, root, Options{Paranoid: true}) }()
	// No wall-clock deadline here: this test is about cancellation, not timeouts, so
	// it must not depend on machine speed. If the generator never starts the loop
	// never exits and go test -timeout reports the hang with a goroutine dump naming
	// this test.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
waitStarted:
	for {
		select {
		case report := <-done:
			t.Fatalf("finished before cancellation: %+v", report)
		case <-ticker.C:
			if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
				break waitStarted
			}
		}
	}
	cancel()
	select {
	case report := <-done:
		if report.Current || report.ExitCode != ExitOperational {
			t.Fatalf("report=%+v", report)
		}
		for _, id := range []string{"a", "z"} {
			found := false
			for _, finding := range report.Findings {
				found = found || (finding.ID == id && finding.Code == "generator_cancelled")
			}
			if !found {
				t.Errorf("missing cancellation for %s: %+v", id, report)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Verify did not stop after cancellation")
	}
	if _, err := os.Stat(filepath.Join(root, "remaining-ran")); !os.IsNotExist(err) {
		t.Fatalf("remaining generator launched: %v", err)
	}
}
