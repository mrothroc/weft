package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This source guard covers production RunID/RunBinding writes, mint calls and
// run_attempt SQL allocation. It is deliberately conservative: new source
// expressions require review. Local aliases are followed; arbitrary interprocedural
// data flow and SQL parameter execution are covered by the behavioral tests.
func TestPoolRunIdentitySourceGuard(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if copyRoot := os.Getenv("WEFT_IDENTITY_GUARD_ROOT"); copyRoot != "" {
		if !filepath.IsAbs(copyRoot) {
			t.Fatal("guard copy root must be absolute")
		}
		root = copyRoot
	}
	inventory, err := inspectRunIdentitySources(root)
	if err != nil {
		t.Fatal(err)
	}
	if inventory.mints == 0 || inventory.allocations == 0 || inventory.writes == 0 || inventory.mintCalls == 0 || inventory.advanceCalls == 0 {
		t.Fatalf("empty run identity inventory: %+v", inventory)
	}
	t.Logf("production identity inventory: %+v", inventory)
}

func TestPoolRunIdentitySourceGuardControls(t *testing.T) {
	for _, source := range []string{"TaskID", "ExecutionID", "RetryCount", "LeaseGeneration"} {
		t.Run(source, func(t *testing.T) {
			// Every control lives outside the checkout; aliases must not hide the source.
			code := "package probe\nfunc capture(input Value) { alias := input." + source + "; run.RunID = alias }"
			_, err := inspectRunIdentityProbe(t, code)
			label := source
			if source == "LeaseGeneration" {
				label = "lease_generation"
			}
			if err == nil || !strings.Contains(err.Error(), "forbidden identity source "+label) {
				t.Fatalf("control did not discriminate %s: %v", source, err)
			}
		})
	}
	for _, probe := range []struct {
		name, expression string
		allocation       bool
	}{
		{"increment_outside_owner", "`UPDATE task_queue SET run_attempt=run_attempt+1`", true},
		{"concatenated_set_comma", "`UPDATE task_queue SET status='x', ` + `run_attempt=0`", true},
		{"unknown_fragment_start", "`run_attempt=0` + p", true},
		{"assignment_followed_by_and", "`UPDATE t SET run_attempt=0 AND x`", true},
		{"set_after_subquery", "`UPDATE t SET x=(SELECT a FROM t WHERE a=1), ` + `run_attempt=0`", true},
		{"quoted_where_in_set", "`UPDATE t SET x='WHERE', run_attempt=0`", true},
		{"commented_where_in_set", "`UPDATE t SET x=1 /* WHERE */, run_attempt=0`", true},
		{"where_read", "`SELECT * FROM t WHERE run_attempt=0`", false},
		{"concatenated_read", "`SELECT * FROM t WHERE a=1 AND ` + p + `run_attempt=0 AND ` + q()", false},
		{"parenthesized_read", "`SELECT * FROM t WHERE (` + `run_attempt=0)`", false},
		{"on_read", "`SELECT * FROM t JOIN u ON run_attempt=0`", false},
		{"and_read", "` AND run_attempt=? AND x`", false},
	} {
		t.Run(probe.name, func(t *testing.T) {
			code := "package probe\nfunc capture(p string) { _ = " + probe.expression + " }"
			inventory, err := inspectRunIdentityProbe(t, code)
			if probe.allocation {
				if err == nil || !strings.Contains(err.Error(), "run_attempt allocation must increment only its independent counter") {
					t.Fatalf("allocation escaped inspection: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "empty run identity inventory") || inventory.allocations != 0 {
				t.Fatalf("read comparison classified as allocation: inventory=%+v err=%v", inventory, err)
			}
		})
	}
	root := t.TempDir()
	for _, dir := range []string{"core", "internal", "plugins"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := inspectRunIdentitySources(root)
	if err == nil || !strings.Contains(err.Error(), "empty run identity inventory") {
		t.Fatalf("empty production census passed: %v", err)
	}
}

func TestHostAttemptSourceGuardControls(t *testing.T) {
	for _, expression := range []string{"generation_counter + 1", "attempt_counter + 2"} {
		root := t.TempDir()
		for _, dir := range []string{"core", "internal/daemon/adhoclease", "plugins"} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		source := "package adhoclease\nfunc Acquire(){ _ = `UPDATE adhoc_run_epochs SET attempt_counter=" + expression + ", generation_counter=generation_counter+1` }"
		if err := os.WriteFile(filepath.Join(root, "internal/daemon/adhoclease/store.go"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := inspectRunIdentitySources(root); err == nil || !strings.Contains(err.Error(), "host attempt allocation must increment only its independent stored counter") {
			t.Fatalf("host allocation mutant %q: %v", expression, err)
		}
	}
}

// Probe files exercise the actual inspector without touching the checkout.
func inspectRunIdentityProbe(t *testing.T, code string) (runSourceInventory, error) {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"core", "internal", "plugins"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "core", "probe.go"), []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	return inspectRunIdentitySources(root)
}
