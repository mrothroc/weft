//go:build darwin || linux

package cli_singleshot

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Lower just the argument to prepare in a private plugin build. No runtime
// switch can change the real admission limit.
func smallCacheProvider(t *testing.T) string {
	t.Helper()
	root, dir := e2eutil.FindRepoRoot(), t.TempDir()
	src := filepath.Join(root, "plugins/weft-local/internal/gatecache/cache.go")
	body, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "prepare(ctx, root, filepath.Base(path), 8<<30)"
	if strings.Count(string(body), marker) != 1 {
		t.Fatal("check cache limit fixture against prepare caller")
	}
	replacement := filepath.Join(dir, "cache.go")
	singleShotWrite(t, replacement, strings.Replace(string(body), marker, "prepare(ctx, root, filepath.Base(path), 5)", 1), 0600)
	raw, err := json.Marshal(map[string]any{"Replace": map[string]string{src: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	singleShotWrite(t, overlay, string(raw), 0600)
	binary := filepath.Join(dir, "weft-local")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-overlay", overlay, "-o", binary, "./cmd/weft-local")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build provider: %v %s", err, out)
	}
	return binary
}

func TestCacheRefusalAuditAndDispatch(t *testing.T) {
	binary := smallCacheProvider(t)
	for _, tc := range []struct{ name, build, mod string }{
		{"combined", "1234", "1"}, {"modules", "1", "12345"},
	} {
		for _, format := range []string{"text", "json"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				f := newSingleShotFixture(t, true)
				matches, err := filepath.Glob(filepath.Join(bundledcache.OverrideRoot(f.cache), "weft-local", "*", "plugin.yaml"))
				if err != nil || len(matches) != 1 {
					t.Fatalf("provider: %v %v", matches, err)
				}
				dest := filepath.Join(f.home, ".weft", "plugins", "weft-local")
				if err := os.CopyFS(dest, os.DirFS(filepath.Dir(matches[0]))); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dest, "bin", "weft-local")
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(binary, target); err != nil {
					t.Fatal(err)
				}
				workflow := strings.ReplaceAll(singleShotWorkflow, "acceptance_check", "verification") + "verification: {commands: [[test, -s, result.txt]]}\n"
				singleShotWrite(t, filepath.Join(f.root, ".weft", "process.yaml"), workflow, 0600)
				singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "exercise verification")
				dir := e2eutil.WorkerRuntime(t, f.home, f.env).HostGoCache()
				singleShotWrite(t, filepath.Join(dir, "build", "entry"), tc.build, 0600)
				singleShotWrite(t, filepath.Join(dir, "mod", "entry"), tc.mod, 0600)
				dir = singleShotGitRoot(t, dir)
				want := fmt.Sprintf("verification_cache: %s uses %d bytes (build %d bytes, mod %d bytes, limit 5 bytes). Stop new evaluations and wait for all cache users to exit. ", singleShotShellQuote(dir), len(tc.build)+len(tc.mod), len(tc.build), len(tc.mod))
				clean := "GOENV=off GOFLAGS= GOCACHE=" + singleShotShellQuote(filepath.Join(dir, "build")) + " go clean -cache"
				if tc.name == "modules" {
					want += "Modules alone reach the limit. Build cleanup will not suffice. Confirm you can restore dependencies before clearing both caches. Then run " + clean + " && GOENV=off GOFLAGS= GOMODCACHE=" + singleShotShellQuote(filepath.Join(dir, "mod")) + " go clean -modcache"
				} else {
					want += "To clean build only, run " + clean
				}
				out, stderr, code := f.run(t, append(f.dispatchArgs(), "--output-format", format)...)
				if code != 3 {
					t.Fatalf("expected escalation, exit %d: %s %s", code, out, stderr)
				}
				check := func(label, raw string) {
					t.Helper()
					var result struct {
						Rows []executor.GateEvaluationRecord `json:"gate_evaluations"`
					}
					if err := json.Unmarshal([]byte(raw), &result); err != nil {
						t.Fatal(err)
					}
					if len(result.Rows) != 1 || result.Rows[0].GateReason != want || len(result.Rows[0].Violations) != 1 || result.Rows[0].Violations[0].Description != want {
						t.Errorf("%s lost refusal: %+v, want %q", label, result.Rows, want)
					}
				}
				check("audit", f.must(t, "tasks", "list_gate_evaluations", "--task-id", f.task))
				if format == "json" {
					check("dispatch", out)
				} else if !strings.Contains(out, "gate_reason="+strconv.Quote(want)+"\n") || !strings.Contains(out, "message="+strconv.Quote(want)+"\n") {
					t.Errorf("dispatch lost refusal: %s", out)
				}
			})
		}
	}
}
