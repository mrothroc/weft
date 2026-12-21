//go:build unix

package enrolltest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func newB1EnrollmentFixture(t *testing.T, inputs fixtureInputs) explicitEnrollmentFixture {
	t.Helper()
	return newEnrollmentFixtureExplicit(t, inputs)
}

func TestB1EnrollmentInputIsolation(t *testing.T) {
	t.Parallel()
	t.Run("overlay-policy", testB1OverlayPolicyIsolation)
	before := os.Environ()
	base := clifixture.ProcessInputs(t)
	saved := base.Clone()
	var commands [2]*exec.Cmd
	var expected [2]clifixture.Observation
	for i, label := range []string{"first", "second"} {
		input := fixtureEnvironment(fixtureInputs{Inputs: base.Paths}, "GO_WEFT_B1_PAIR", label)
		f := newB1EnrollmentFixture(t, input)
		commands[i] = enrollmentChildExplicit(t, f.inputs, "enroll-cli")
		want := fixtureEnvironment(f.inputs, "GO_WEFT_B1_PAIR", label)
		expected[i] = clifixture.Expected(want.Environ(), commands[i].Dir)
	}
	clifixture.AssertPair(t, before, base.WorkingDir, commands, expected)
	if !reflect.DeepEqual(base, saved) {
		t.Fatal("b1_isolation_refused: enrollment base mutated")
	}
}

// The existing builder receives the same immutable fixture inputs as its children.
func buildB1EnrollmentOverlay(t *testing.T, inputs fixtureInputs, changes map[string][]byte) string {
	t.Helper()
	return enrollmenttest.BuildOverlay(t, changes, inputs)
}

func TestB1EnrollmentCompilerIsolation(t *testing.T) {
	t.Parallel()
	before := os.Environ()
	base := clifixture.ProcessInputs(t)
	var inputs [2]fixtureInputs
	var binaries [2]string
	changes := map[string][]byte{}
	enrollmentFailureTraceOverlay(t, changes)
	for i, label := range []string{"compiler-first", "compiler-second"} {
		inputs[i] = fixtureEnvironment(fixtureInputs{Inputs: base.Paths}, "HOME", t.TempDir())
		inputs[i] = fixtureEnvironment(inputs[i], "GO_WEFT_B1_PAIR", label)
	}
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Go(func() { binaries[i] = buildB1EnrollmentOverlay(t, inputs[i], changes) })
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	var commands [2]*exec.Cmd
	var expected [2]clifixture.Observation
	for i, binary := range binaries {
		b1RequireCompilerSnapshot(t, inputs[i], binary)
		inputs[i] = fixtureEnvironment(inputs[i], "GO_WEFT_ENROLL_TEST_BINARY", binary)
		commands[i] = enrollmentChildExplicit(t, inputs[i], "enroll-cli")
		expected[i] = clifixture.Expected(inputs[i].Environ(), commands[i].Dir)
	}
	clifixture.AssertPair(t, before, base.WorkingDir, commands, expected)
}

// Independent expected-input calculation consumes the owner's already-classified
// flag record. It never parses flags or resolves/builds another compiler.
func b1RequireCompilerSnapshot(t *testing.T, inputs fixtureInputs, binary string) {
	t.Helper()
	var verified struct {
		ReceiptPath string
		Recipe      struct{ EnvironmentSHA string }
		Inputs      struct{ EnvironmentFlags []string }
	}
	raw, err := os.ReadFile(binary + ".verified.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &verified); err != nil {
		t.Fatal(err)
	}
	var c cliartifact.BuildContext
	raw, err = os.ReadFile(inputs.Getenv("GO_WEFT_CLI_BUILD_CONTEXT"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, entry := range inputs.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	for key, value := range c.BuildEnvironment {
		if key != "GOTOOLDIR" && key != "GOMOD" && key != "GOVERSION" {
			values[key] = value
		}
	}
	values["GO_WEFT_CLI_REAL_GO"] = c.Go
	values["GO_WEFT_CLI_GO_SHIM"] = c.GoShim
	var flags []string
	for _, flag := range verified.Inputs.EnvironmentFlags {
		flags = append(flags, "'"+flag+"'")
	}
	values["GOFLAGS"] = strings.Join(flags, " ")
	values["GO_WEFT_CLI_DRIVER_DELTA"] = string(cliartifact.EnrollmentOverlay)
	values["GO_WEFT_CLI_COMPILE_REPLAY"] = "1"
	values["GO_WEFT_CLI_RECIPE_FILE"] = verified.ReceiptPath
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	raw, err = json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x", sha256.Sum256(raw))
	if want != verified.Recipe.EnvironmentSHA {
		t.Error("b1_compile_refused: snapshot environment differs from executed receipt")
	}
}

func testB1OverlayPolicyIsolation(t *testing.T) {
	before := os.Environ()
	base := captureFixtureInputs()
	dir := t.TempDir()
	owner, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	for i, label := range []string{"first", "second"} {
		expected := map[string]string{"/fixture/source.go": "/fixture/" + label + ".go"}
		raw, err := json.Marshal(struct{ Replace map[string]string }{expected})
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("policy-%d.json", i)
		if err = owner.WriteFile(name, raw, 0600); err != nil {
			t.Fatal(err)
		}
		inputs := fixtureEnvironment(base, "GO_WEFT_ENROLL_MUTANT_OVERLAY", filepath.Join(dir, name))
		actual := enrollmenttest.OverlayBase(t, inputs)
		if !reflect.DeepEqual(actual, expected) {
			t.Error("b1_overlay_refused: captured policy not selected")
		}
	}
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("b1_overlay_refused: parent environment changed")
	}
}
