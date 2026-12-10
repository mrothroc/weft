//go:build unix

package cliartifact

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

// Suppression/preparation mutants run this fixed recorder ONLY. No real
// compiler or helper build follows deliberately weakened telemetry settings.
func testBTelemetryRecorder(t *testing.T) {
	a := bNewAdmission(t, "main")
	a = bCompile(t, a, "./tools/cli-test-build-context", []string{"build", "-p", "1"}, map[string][]byte{
		"tools/cli-test-build-context/p2_fixture_entry_guard.go": a.Guard,
		"tools/cli-test-build-context/main.go":                   bGuardianSource(a.Pool, "@record"),
	})
	a.Limit = 1500 * time.Millisecond
	if err := a.check(false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), a.Limit)
	defer cancel()
	var command *exec.Cmd
	calls := 0
	factory := func(args ...string) *exec.Cmd {
		calls++
		if err := a.check(false); err != nil {
			t.Fatal(err)
		}
		command = configureOwnedGoCommand(exec.CommandContext(ctx, a.Binary, args...))
		return command
	}
	defer func() {
		if command != nil && command.Process != nil {
			err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
			if err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("BLOCKED: recorder group kill: %v", err)
			}
			// CombinedOutput already did the single Wait/reap, even on cancellation.
			if command.ProcessState == nil {
				t.Error("recorder not reaped")
			}
		}
	}()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(home, "cache")
	modules := filepath.Join(home, "modules")
	env := []string{"HOME=" + home, "GOCACHE=" + cache, "GOMODCACHE=" + modules, "XDG_CONFIG_HOME=foreign", "APPDATA=foreign", "GO_TELEMETRY_CHILD=wrong"}
	_ = gotestenv.NoTelemetry(t, env, home, factory)
	raw, err := bReadFixture(filepath.Join(a.Pool, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Args   []string
		Dir    string
		Values map[string]string
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{"HOME": home, "GOCACHE": cache, "GOMODCACHE": modules, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "APPDATA": filepath.Join(home, "AppData", "Roaming"), "GO_TELEMETRY_CHILD": ""}
	if calls != 1 || !reflect.DeepEqual(recorded.Args, []string{"telemetry", "off"}) || recorded.Dir != home || !reflect.DeepEqual(recorded.Values, expected) {
		t.Fatalf("telemetry recorder lost argv/Dir/Env: calls=%d record=%+v", calls, recorded)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("recorder exceeded deadline")
	}
	t.Log("fixed recorder verified exact telemetry/off argv, owned HOME/Dir/config and unchanged caches")
}
