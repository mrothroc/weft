package clifixture

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func ProcessInputs(t *testing.T) runtimepath.ProcessInputs {
	t.Helper()
	inputs := runtimepath.CaptureProcess()
	if inputs.WorkingDirErr != nil {
		t.Fatal(inputs.WorkingDirErr)
	}
	return inputs
}

var ObservedKeys = []string{"HOME", "USERPROFILE", "WEFT_HOME", "WEFT_DB", runtimepath.Env, runtimepath.AuthorityEnv, "WEFT_BUNDLED_PLUGIN_CACHE", "GO_WEFT_B1_PAIR", "GO_WEFT_B1_ABSENT", "WEFT_TEST_PEM_STREAM"}

type Observation struct {
	Environment            map[string]*string
	WorkingDir             string
	RedactionPresent       map[string]bool
	SyntheticSecretMatches bool
}

func Expected(env []string, dir string) Observation {
	result := Observation{Environment: map[string]*string{}, WorkingDir: dir}
	input := runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: env}}
	for _, key := range ObservedKeys {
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

func AssertPair(t *testing.T, before []string, cwd string, commands [2]*exec.Cmd, expected [2]Observation) {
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
		var got Observation
		if err := json.Unmarshal(r.raw, &got); err != nil {
			t.Errorf("b1_isolation_refused: child %d output: %v", i, err)
			continue
		}
		for _, key := range ObservedKeys {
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
