package capstones

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func ahDocregions(t *testing.T, h ahHost) {
	for _, failure := range []bool{false, true} {
		name := "coverage_and_independent_drift"
		if failure {
			name = "coverage_and_generator_failure"
		}
		t.Run(name, func(t *testing.T) {
			f := e2eutil.NewIsolatedEnv(t)
			ahGit(t, f.Root, f.Env, "init", "-q")
			region := func(id string) string {
				return fmt.Sprintf("<!-- weft:generated id=%s -->\nold\n<!-- /weft:generated id=%s -->\n", id, id)
			}
			ahWrite(t, filepath.Join(f.Root, "docs/orphan.md"), region("orphan"))
			ahWrite(t, filepath.Join(f.Root, "docs/good.md"), region("good"))
			registry := "version: 1\ngenerators:\n  good: {command: [/bin/sh, -c, \"printf 'fresh\\n'\"], description: fixture, target: docs/good.md, timeout: 5s}\n"
			code := 1
			if failure {
				code = 2
				registry += "  bad: {command: [/bin/sh, -c, 'exit 7'], description: fixture, target: docs/bad.md, timeout: 5s}\n"
				ahWrite(t, filepath.Join(f.Root, "docs/bad.md"), region("bad"))
			}
			ahWrite(t, filepath.Join(f.Root, ".weft/doc-generators.yaml"), registry)
			ahGit(t, f.Root, f.Env, "add", "docs")
			r := f.CLI(t, h.binary, code, "doc-regions", "verify", "--output", "json")
			m := e2eutil.DecodeObject(t, r.Out)
			ahFields(t, m, map[string]any{"exit_code": code, "current": false})
			raw, _ := json.Marshal(m["findings"])
			var findings []struct{ Code, ID, File string }
			if err := json.Unmarshal(raw, &findings); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"orphan": "orphan_region", "good": "stale_region"}
			if failure {
				want["bad"] = "generator_failed"
			}
			for id, code := range want {
				found := false
				for _, finding := range findings {
					found = found || (finding.ID == id && finding.Code == code && finding.File == "docs/"+id+".md")
				}
				if !found {
					t.Errorf("missing finding (%s,%s,docs/%s.md): %s", code, id, id, raw)
				}
			}
			if e2eutil.ReadTestFile(t, filepath.Join(f.Root, "docs/good.md")) != region("good") {
				t.Fatal("verify changed target bytes")
			}
		})
	}
}

func ahPluginCheck(t *testing.T, h ahHost) {
	for _, tc := range []struct{ name, plugin, outcome string }{{"absent_named_plugin", "absent-probe", "PLUGIN_ABSENT"}, {"empty_applicable_scope", "", "NOT_APPLICABLE"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := e2eutil.NewIsolatedEnv(t)
			args := []string{"plugin", "check", "--output", "json"}
			if tc.plugin != "" {
				args = append(args, tc.plugin)
			}
			m := e2eutil.DecodeObject(t, f.CLI(t, h.binary, 3, args...).Out)
			ahFields(t, m, map[string]any{"outcome": tc.outcome, "exit_code": 3})
			emitted, ok := m["outcome"].(string)
			if !ok || emitted == "" {
				t.Fatalf("plugin check outcome missing from parsed output: %v", m["outcome"])
			}
			h.observe("plugin", 3, emitted)
		})
	}
	for _, sentinel := range []bool{false, true} {
		name := "unreadable_artifact"
		if sentinel {
			name = "workspace_alignment_honest_sentinel"
		}
		t.Run(name, func(t *testing.T) {
			f := e2eutil.NewIsolatedEnv(t)
			dir := filepath.Join(f.Root, ".weft/plugins/probe")
			binary := filepath.Join(dir, "probe")
			if sentinel {
				binary = h.binary
			} else {
				ahWrite(t, binary, "#!/bin/sh\nexit 99\n")
				if err := os.Chmod(binary, 0700); err != nil {
					t.Fatal(err)
				}
			}
			ahWrite(t, filepath.Join(dir, "plugin.yaml"), fmt.Sprintf("name: probe\nversion: 1.0.0\ntransport: stdio\nbinary: %q\ncomponents:\n  tools: {enabled: true}\n", binary))
			m := e2eutil.DecodeObject(t, f.CLI(t, h.binary, 2, "plugin", "check", "probe", "--output", "json").Out)
			ahFields(t, m, map[string]any{"outcome": "UNVERIFIABLE", "exit_code": 2})
			emitted, ok := m["outcome"].(string)
			if !ok || emitted == "" {
				t.Fatalf("plugin check outcome missing from parsed output: %v", m["outcome"])
			}
			h.observe("plugin", 2, emitted)
			plugins, ok := m["plugins"].([]any)
			if !ok || len(plugins) != 1 {
				t.Fatalf("scoped plugin rows: %v", m)
			}
			p := plugins[0].(map[string]any)
			ahFields(t, p, map[string]any{"name": "probe", "source": "project", "outcome": "UNVERIFIABLE"})
			if sentinel {
				rows, ok := p["modules"].([]any)
				if !ok || len(rows) == 0 {
					t.Fatalf("workspace alignment sentinel changed: add real MATCH/DIVERGED e2e coverage: %v", p)
				}
				for _, raw := range rows {
					row := raw.(map[string]any)
					reason := row["reason"]
					if row["direction"] != "unverifiable" || (reason != "host_version_unavailable" && reason != "plugin_version_unavailable" && reason != "local_replacement") {
						t.Fatalf("workspace alignment sentinel changed: %v", row)
					}
				}
				t.Logf("HONEST SENTINEL: workspace operands unavailable; MATCH/DIVERGED pinned by TestCompareDirections/TestCompareUnknown/TestComparePartialEvidence and TestPluginCheckEnvelopes; report=%v", m)
			} else if reason, _ := p["reason"].(string); !strings.HasPrefix(reason, "plugin_build_info_missing:") {
				t.Fatalf("wrong assessment reason: %v", p)
			}
		})
	}
	t.Run("invalid_invocation", func(t *testing.T) {
		f := e2eutil.NewIsolatedEnv(t)
		r := f.CLI(t, h.binary, 2, "plugin", "check", "--output", "yaml")
		if json.Valid([]byte(r.Out)) {
			t.Fatal("invalid invocation unexpectedly returned assessment")
		}
	})
}
