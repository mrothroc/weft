package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type b1WorkerFixture int

const (
	b1LargeDump b1WorkerFixture = iota
	b1PEMDriver
	b1ReaderError
)

// Environment and directory are owned by this fixture invocation, never the
// process. The three policies preserve the original normal-parent routes.
func b1WorkerCommand(ctx context.Context, exe string, inputs runtimepath.ProcessInputs, kind b1WorkerFixture, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = inputs.WorkingDir
	cmd.Env = b1WorkerEnvironment(inputs, kind)
	return cmd
}
func b1WorkerEnvironment(inputs runtimepath.ProcessInputs, kind b1WorkerFixture) []string {
	env := inputs.Environ()
	if kind == b1PEMDriver {
		return env
	}
	remove := map[string]bool{}
	for _, key := range redaction.EnvKeys() {
		remove[key] = true
	}
	if kind == b1ReaderError {
		remove[runtimepath.Env] = true
	}
	clean := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !remove[key] {
			clean = append(clean, entry)
		}
	}
	return clean
}

type b1Observation = clifixture.Observation

func b1ProcessInputs(t *testing.T) runtimepath.ProcessInputs {
	t.Helper()
	return clifixture.ProcessInputs(t)
}
func b1Expected(env []string, dir string) b1Observation { return clifixture.Expected(env, dir) }
func b1AssertPair(t *testing.T, before []string, cwd string, commands [2]*exec.Cmd, expected [2]b1Observation) {
	t.Helper()
	clifixture.AssertPair(t, before, cwd, commands, expected)
}

func TestB1ChildEnvironmentProbe(t *testing.T) {
	if os.Getenv("GO_WEFT_B1_ENV_PROBE") != "1" {
		return
	}
	observed := b1Observation{Environment: map[string]*string{}}
	for _, key := range clifixture.ObservedKeys {
		value, present := os.LookupEnv(key)
		if present {
			observed.Environment[key] = &value
		} else {
			observed.Environment[key] = nil
		}
	}
	observed.RedactionPresent = map[string]bool{}
	for _, key := range redaction.EnvKeys() {
		_, observed.RedactionPresent[key] = os.LookupEnv(key)
	}
	observed.SyntheticSecretMatches = os.Getenv("WEFT_API_TOKEN") == "synthetic-"+os.Getenv("GO_WEFT_B1_PAIR")
	var err error
	observed.WorkingDir, err = os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(observed); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestB1WorkerInputIsolation(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind b1WorkerFixture
	}{{"large", b1LargeDump}, {"pem", b1PEMDriver}, {"reader", b1ReaderError}} {
		t.Run(tc.name, func(t *testing.T) {
			before := os.Environ()
			base := b1ProcessInputs(t)
			original := base.Clone()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			var commands [2]*exec.Cmd
			var expected [2]b1Observation
			for i, label := range []string{"first", "second"} {
				input := base.Clone()
				paths := fixtureEnvironment(fixtureInputs{input.Paths}, "GO_WEFT_B1_PAIR", label)
				paths = fixtureEnvironment(paths, "HOME", t.TempDir())
				paths = fixtureEnvironment(paths, "WEFT_API_TOKEN", "synthetic-"+label)
				paths = paths.WithEnv("GO_WEFT_B1_ABSENT", nil)
				if i == 1 {
					paths = fixtureEnvironment(paths, "GO_WEFT_B1_ABSENT", "")
				}
				input.Paths = paths.Inputs
				input.WorkingDir = t.TempDir()
				env := input.Environ()
				if tc.kind == b1LargeDump || tc.kind == b1ReaderError {
					keys := map[string]bool{}
					for _, key := range redaction.EnvKeys() {
						keys[key] = true
					}
					if tc.kind == b1ReaderError {
						keys[runtimepath.Env] = true
					}
					var clean []string
					for _, entry := range env {
						key, _, _ := strings.Cut(entry, "=")
						if !keys[key] {
							clean = append(clean, entry)
						}
					}
					env = clean
				}
				commands[i] = b1WorkerCommand(t.Context(), exe, input, tc.kind, "unused")
				expected[i] = b1Expected(env, input.WorkingDir)
			}
			b1AssertPair(t, before, base.WorkingDir, commands, expected)
			if !reflect.DeepEqual(base, original) {
				t.Fatal("b1_isolation_refused: captured base mutated")
			}
		})
	}
}
