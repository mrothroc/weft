package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type b1WorkerFixture int

const (
	b1LargeDump b1WorkerFixture = iota
	b1PEMDriver
	b1ReaderError
)

func b1ProcessInputs(t *testing.T) runtimepath.ProcessInputs {
	t.Helper()
	inputs := runtimepath.CaptureProcess()
	if inputs.WorkingDirErr != nil {
		t.Fatal(inputs.WorkingDirErr)
	}
	return inputs
}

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

var b1ObservedKeys = []string{"HOME", "USERPROFILE", "WEFT_HOME", "WEFT_DB", runtimepath.Env, runtimepath.AuthorityEnv, "WEFT_BUNDLED_PLUGIN_CACHE", "GO_WEFT_B1_PAIR", "GO_WEFT_B1_ABSENT", "WEFT_TEST_PEM_STREAM"}

type b1Observation struct {
	Environment            map[string]*string
	WorkingDir             string
	RedactionPresent       map[string]bool
	SyntheticSecretMatches bool
}

func TestB1ChildEnvironmentProbe(t *testing.T) {
	if os.Getenv("GO_WEFT_B1_ENV_PROBE") != "1" {
		return
	}
	observed := b1Observation{Environment: map[string]*string{}}
	for _, key := range b1ObservedKeys {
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

func b1Expected(env []string, dir string) b1Observation {
	result := b1Observation{Environment: map[string]*string{}, WorkingDir: dir}
	input := runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: env}}
	for _, key := range b1ObservedKeys {
		value, ok := input.LookupEnv(key)
		if ok {
			result.Environment[key] = &value
		} else {
			result.Environment[key] = nil
		}
	}
	result.RedactionPresent = map[string]bool{}
	for _, key := range redaction.EnvKeys() {
		_, result.RedactionPresent[key] = input.LookupEnv(key)
	}
	secret, _ := input.LookupEnv("WEFT_API_TOKEN")
	label, _ := input.LookupEnv("GO_WEFT_B1_PAIR")
	result.SyntheticSecretMatches = secret == "synthetic-"+label
	return result
}

func b1AssertPair(t *testing.T, before []string, cwd string, commands [2]*exec.Cmd, expected [2]b1Observation) {
	t.Helper()
	var result [2]struct {
		raw []byte
		err error
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, cmd := range commands {
		cmd.Args = []string{cmd.Path, "-test.run=^TestB1ChildEnvironmentProbe$"}
		cmd.Env = append(cmd.Env, "GO_WEFT_B1_ENV_PROBE=1")
		wg.Go(func() { <-start; result[i].raw, result[i].err = cmd.Output() })
	}
	close(start)
	wg.Wait()
	for i, r := range result {
		if r.err != nil {
			t.Errorf("b1_isolation_refused: child %d: %v", i, r.err)
			continue
		}
		var got b1Observation
		if err := json.Unmarshal(r.raw, &got); err != nil {
			t.Errorf("b1_isolation_refused: child %d output: %v", i, err)
			continue
		}
		for _, key := range b1ObservedKeys {
			if !reflect.DeepEqual(got.Environment[key], expected[i].Environment[key]) {
				t.Errorf("b1_isolation_refused: child %d key %s differs", i, key)
			}
		}
		if !reflect.DeepEqual(got.RedactionPresent, expected[i].RedactionPresent) || got.SyntheticSecretMatches != expected[i].SyntheticSecretMatches {
			t.Errorf("b1_isolation_refused: child %d secret policy/mapping differs", i)
		}
		physical, err := filepath.EvalSymlinks(expected[i].WorkingDir)
		if err != nil || got.WorkingDir != physical {
			t.Errorf("b1_isolation_refused: child %d cwd differs", i)
		}
	}
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Error("b1_isolation_refused: parent environment changed")
	}
	after, err := os.Getwd()
	if err != nil || after != cwd {
		t.Error("b1_isolation_refused: parent cwd changed")
	}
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
