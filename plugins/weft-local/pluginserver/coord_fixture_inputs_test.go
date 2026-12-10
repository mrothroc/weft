package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

const coordInputsMissing = "coordination fixture explicit runtime inputs missing or inconsistent"

// This is test composition validation, not a path resolver or ambient adapter.
func copyCoordInputs(t testing.TB, inputs runtimepath.Inputs) runtimepath.Inputs {
	t.Helper()
	for _, path := range []string{inputs.Home, inputs.RuntimeDir, inputs.AuthorityDir, inputs.TempDir} {
		if !filepath.IsAbs(path) {
			t.Fatalf("%s", coordInputsMissing)
		}
	}
	if inputs.HomeErr != nil || len(inputs.Environment) == 0 {
		t.Fatalf("%s", coordInputsMissing)
	}
	process := runtimepath.ProcessInputs{Paths: inputs}
	for key, want := range map[string]string{"HOME": inputs.Home, runtimepath.Env: inputs.RuntimeDir, runtimepath.AuthorityEnv: inputs.AuthorityDir, "TMPDIR": inputs.TempDir} {
		if got, present := process.LookupEnv(key); !present || got != want {
			t.Fatalf("%s: %s", coordInputsMissing, key)
		}
	}
	return process.Clone().Paths
}

func (f *coordFixture) runtimeInputs(t testing.TB) runtimepath.Inputs {
	t.Helper()
	if f == nil {
		t.Fatalf("%s", coordInputsMissing)
	}
	return copyCoordInputs(t, f.inputs)
}

func (f *coordFixture) environ(t testing.TB) []string {
	t.Helper()
	return (runtimepath.ProcessInputs{Paths: f.runtimeInputs(t)}).Environ()
}

func TestCoordFixtureInputsIsolation(t *testing.T) {
	first, second := newCoordFixture(t), newCoordFixture(t)
	a, b := first.runtimeInputs(t), second.runtimeInputs(t)
	for name, pair := range map[string][2]string{"home": {a.Home, b.Home}, "runtime": {a.RuntimeDir, b.RuntimeDir}, "authority": {a.AuthorityDir, b.AuthorityDir}, "temp": {a.TempDir, b.TempDir}, "source": {first.root, second.root}} {
		if pair[0] == pair[1] {
			t.Fatalf("fixtures share %s: %q", name, pair[0])
		}
	}
	if err := os.WriteFile(filepath.Join(a.Home, "fixture-owner"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.Home, "fixture-owner")); !os.IsNotExist(err) {
		t.Fatalf("home write crossed fixtures: %v", err)
	}
	first.reserve(t)
	if first.count(t, "adhoc_task_guards") != 1 || second.count(t, "adhoc_task_guards") != 0 {
		t.Fatal("task guard crossed fixture stores")
	}
	second.reserve(t)
	if second.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("second authority could not independently reserve")
	}
	host, err := reopenReferenceHost(t, first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	if _, err := host.ReferenceKeys(t.Context(), "weft-local"); err != nil {
		t.Fatal("private authority reopen failed", err)
	}
}

func TestCoordFixtureInputsCopies(t *testing.T) {
	f := newCoordFixture(t)
	copied := *f
	inputs := copied.runtimeInputs(t)
	wantHome, wantEntry := inputs.Home, inputs.Environment[0]
	option := weftlocal.WithRuntimeInputs(inputs)
	inputs.Home = "changed-copy"
	inputs.Environment[0] = "CHANGED_COPY=1"
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), option)
	if err != nil {
		t.Fatal(err)
	}
	got := p.RuntimeInputs()
	if got.Home != wantHome || got.Environment[0] != wantEntry {
		t.Fatal("plugin option retained mutable caller inputs")
	}
	got.Environment[0] = "CHANGED_PLUGIN_COPY=1"
	if p.RuntimeInputs().Environment[0] != wantEntry || f.runtimeInputs(t).Environment[0] != wantEntry || copied.runtimeInputs(t).Home != wantHome {
		t.Fatal("plugin or fixture accessor exposed mutable environment storage")
	}
	environment := f.environ(t)
	environment[0] = "CHANGED_CHILD_COPY=1"
	if f.environ(t)[0] != wantEntry {
		t.Fatal("child environment aliases fixture inputs")
	}
}

func TestCoordFixtureRegistrationAttachment(t *testing.T) {
	f := newCoordFixture(t)
	// This must fail if the fixture's final registration or attachment is lost.
	f.reserve(t)
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry()
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return r.HandleRequest(ctx, "input-control", hostproto.ComponentDaemon, method, raw)
	}
	if _, err := invoke(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`)); err == nil {
		t.Fatal("empty registry accepted a contract request")
	}
	launcher := conformancetest.NewAdhocLauncher(t, "weft-local")
	registerTaskAdhocLaunchHandlers(r, p, launcher.Bootstrap, nil)
	raw, err := json.Marshal(daemonproto.AdhocScopeParams{Version: 2, TaskRef: f.task, ExpectedScope: f.adapter.Scope.Attachment()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(t.Context(), daemonproto.MethodTaskAdhocScope, raw); err == nil {
		t.Fatal("unattached issuer accepted a scope request")
	}
	launcher.Attach(t, invoke, f.adapter.Bootstrap)
	response, err := invoke(t.Context(), daemonproto.MethodTaskAdhocScope, raw)
	if err != nil {
		t.Fatal("signed attachment did not enable scope", err)
	}
	var scope daemonproto.AdhocScopeResult
	if err := json.Unmarshal(response, &scope); err != nil || scope.AdhocEffectScope != f.adapter.Scope {
		t.Fatalf("attachment changed fixture scope: %+v %v", scope, err)
	}
}

const coordInputsRole = "WEFT_TEST_COORD_INPUT_ROLE"

func TestCoordFixtureMissingInputsHelper(t *testing.T) {
	role := os.Getenv(coordInputsRole)
	if role == "" {
		return
	}
	switch role {
	case "nil_fixture":
		var f *coordFixture
		f.runtimeInputs(t)
	case "empty_literal":
		(&coordFixture{}).runtimeInputs(t) // Deliberately omit explicit inputs.
	case "mismatched_child":
		f := newCoordFixture(t)
		f.inputs.Environment = append(f.inputs.Environment, "HOME=wrong-home")
		f.runtimeInputs(t)
	default:
		t.Fatalf("unknown input control role %q", role)
	}
	t.Fatal("missing fixture inputs were accepted")
}

func TestCoordFixtureMissingInputsControls(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"nil_fixture", "empty_literal", "mismatched_child"} {
		t.Run(role, func(t *testing.T) {
			cmd := exec.Command(binary, "-test.run=^TestCoordFixtureMissingInputsHelper$", "-test.count=1", "-test.v")
			for _, value := range os.Environ() {
				if !strings.HasPrefix(value, coordInputsRole+"=") {
					cmd.Env = append(cmd.Env, value)
				}
			}
			cmd.Env = append(cmd.Env, coordInputsRole+"="+role)
			output, runErr := cmd.CombinedOutput()
			var exit *exec.ExitError
			text := string(output)
			if !errors.As(runErr, &exit) || exit.ExitCode() != 1 || !strings.Contains(text, coordInputsMissing) || !strings.Contains(text, "--- FAIL: TestCoordFixtureMissingInputsHelper") || strings.Contains(text, "panic:") || strings.Contains(text, "missing fixture inputs were accepted") {
				t.Fatalf("missing inputs did not fail attributably: %v\n%s", runErr, text)
			}
		})
	}
}
