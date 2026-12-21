//go:build unix

package recoverytest

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestWorkspaceRecoveryStartupWithoutPluginApp(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	for _, verb := range []string{"recovery-list", "recovery-reclaim", "recovery-discard", "list"} {
		t.Run(verb, func(t *testing.T) {
			var fixture string
			if verb == "recovery-discard" {
				fixture = "inspection"
			}
			record, digest := f.workspace(t, verb, fixture)
			if err := os.WriteFile(filepath.Join(f.source, ".weft", "config.json"), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{verb}
			switch verb {
			case "recovery-reclaim":
				args = append(args, record.WorkspaceID, "--expected-record", digest, "--discard")
			case "recovery-discard":
				args = append(args, record.WorkspaceID, "--expected-record", digest, "--reason", "finish inspection")
			}
			out, err := workspaceRecoveryChild(t, f.source, args...).CombinedOutput()
			if verb == "list" {
				if err == nil || !strings.Contains(string(out), "loading config") {
					t.Fatalf("ordinary workspace list did not register the App: %v\n%s", err, out)
				}
				return
			}
			if verb == "recovery-reclaim" {
				// Reclaim still bypasses App boot. Malformed configuration
				// prevents its provider ownership check, so it must preserve the tree.
				if err == nil || !strings.Contains(string(out), "provider hold scan unavailable") {
					t.Fatalf("reclaim did not refuse unresolved provider ownership: %v\n%s", err, out)
				}
				if _, err := os.Stat(record.RootDir); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil || !strings.Contains(string(out), record.WorkspaceID) {
				t.Fatalf("%s did not reach host authority: %v\n%s", verb, err, out)
			}
			t.Logf("%s reached host authority", verb)
		})
	}
}

func workspaceRecoveryChild(t *testing.T, source string, args ...string) *exec.Cmd {
	t.Helper()
	executable := cliartifact.RequiredCLIExecutable(t)
	child := exec.CommandContext(t.Context(), executable, append([]string{"-test.run=^TestAdhocEnrollProcess$", "--", "enroll-cli", "workspace"}, args...)...)
	child.Dir = source
	return child
}

func TestWorkspaceRecoveryStartupEntersMaintenanceJournal(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "inspection-run", "inspection")
	maintenancetest.PublishIntent(t, f.source)
	for _, args := range [][]string{
		{"recovery-list"},
		{"recovery-reclaim", record.WorkspaceID, "--expected-record", digest, "--discard"},
		{"recovery-discard", record.WorkspaceID, "--expected-record", digest, "--reason", "finish inspection"},
	} {
		t.Run(args[0], func(t *testing.T) {
			out, err := workspaceRecoveryChild(t, f.source, args...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), "maintenance") || !strings.Contains(string(out), "plan") {
				t.Fatalf("startup ignored the published maintenance intent: %v\n%s", err, out)
			}
			if _, err := os.Stat(record.RootDir); err != nil {
				t.Fatalf("maintenance refusal lost the tree: %v", err)
			}
		})
	}
}

func TestWorkspaceRecoveryDiscardConcurrentOperators(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "inspection-run", "inspection")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, trace := t.TempDir(), filepath.Join(t.TempDir(), "removals")
	wrapper := "#!/bin/sh\nif [ \"$3\" = worktree ] && [ \"$4\" = remove ]; then echo remove >> \"$WEFT_FIXTURE_TRACE\"; fi\nexec \"$WEFT_FIXTURE_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_FIXTURE_GIT", git)
	t.Setenv("WEFT_FIXTURE_TRACE", trace)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	args := []string{"recovery-discard", record.WorkspaceID, "--expected-record", digest, "--reason", "finish inspection"}
	var group sync.WaitGroup
	var outputs [2][]byte
	var results [2]error
	for i := range results {
		child := workspaceRecoveryChild(t, f.source, args...)
		group.Go(func() { outputs[i], results[i] = child.CombinedOutput() })
	}
	group.Wait()
	if results[0] != nil && results[1] != nil {
		t.Fatalf("neither operator completed: %v\n%s\n%s", results, outputs[0], outputs[1])
	}
	if out, err := workspaceRecoveryChild(t, f.source, args...).CombinedOutput(); err != nil || !strings.Contains(string(out), "\"replayed\":true") {
		t.Fatalf("exact retry did not read original receipt: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(trace); err != nil || string(data) != "remove\n" {
		t.Fatalf("expected one physical Git removal: %q, %v", data, err)
	}
}

func TestWorkspaceRecoveryDiscardUncertainRemoval(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "inspection-run", "inspection")
	cmd := recoveryCommand(t, "recovery-discard")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\n\"$WEFT_FIXTURE_GIT\" \"$@\" || exit $?\nif [ \"$3\" = worktree ] && [ \"$4\" = remove ]; then exit 23; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_FIXTURE_GIT", git)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	flags := []string{record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "finish inspection"}
	db, err := sql.Open("sqlite", filepath.Join(f.source, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	for i := range 2 {
		t.Run(fmt.Sprintf("attempt-%d", i), func(t *testing.T) {
			_, err := callRecoveryCommand(t, cmd, flags...)
			var id, state string
			if dbErr := db.QueryRow("SELECT operation_id,state FROM adhoc_operations WHERE run_id=? AND kind='reconcile'", record.RunID).Scan(&id, &state); dbErr != nil || state != "uncertain" {
				t.Fatalf("discard audit lacks uncertain state: %s, %v", state, dbErr)
			}
			if err == nil || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "uncertain") || !strings.Contains(err.Error(), "weft workspace recovery-list") {
				t.Fatalf("missing uncertain diagnostic: %v", err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(record.RootDir), "record.json")); err != nil {
				t.Fatalf("uncertainty lost inspection metadata: %v", err)
			}
			t.Log("uncertain attempt retained the operation ID and inspection metadata")
		})
	}
}
