//go:build unix

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestB2EnrollmentCaptureOnce(t *testing.T) {
	keys := []string{"HOME", "USERPROFILE", "WEFT_HOME", "WEFT_DB", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PLUGIN_ENV_MODE", "WEFT_WORKER_CREDENTIAL", runtimepath.Env, runtimepath.AuthorityEnv}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			for _, state := range []string{"absent", "empty", "conflicting"} {
				t.Run(state, func(t *testing.T) {
					base := captureFixtureInputs()
					var value *string
					if state != "absent" {
						v := ""
						if state == "conflicting" {
							v = "captured-value"
						}
						value = &v
					}
					base = base.WithEnv(key, value)
					saved := base.Environ()
					t.Setenv(key, "ambient-changed-after-capture")
					before := os.Environ()
					f := newIssuerProcessFixture(t, "", false, base)
					if !reflect.DeepEqual(os.Environ(), before) {
						t.Fatal("b2_capture_refused: issuer fixture changed parent environment")
					}
					cmd := b2IssuerCommand(t, f)
					got, ok := (runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: cmd.Env}}).LookupEnv(key)
					// Fixture-owned home/cache/db/authority overrides are checked by the pair.
					if key == "WEFT_PLUGIN_ENV_MODE" || key == "WEFT_WORKER_CREDENTIAL" || key == runtimepath.Env {
						if ok != (value != nil) || value != nil && got != *value {
							t.Fatal("b2_capture_refused: ambient recaptured instead of explicit input")
						}
					}
					if !reflect.DeepEqual(base.Environ(), saved) {
						t.Fatal("b2_capture_refused: caller snapshot mutated")
					}
				})
			}
		})
	}
}

func TestB2EnrollmentConfigPair(t *testing.T) {
	before := os.Environ()
	base := captureFixtureInputs()
	var pair [2]explicitEnrollmentFixture
	for i := range pair {
		pair[i] = newEnrollmentFixtureExplicit(t, base)
	}
	var wg sync.WaitGroup
	for i := range pair {
		wg.Go(func() {
			f := pair[i]
			cfg := f.seed(t)
			got := enrollmentConfig(t, f.root, f.inputs)
			if got.Path != cfg.Path || got.IssuerDirectory != cfg.IssuerDirectory || got.Layout.Root != cfg.Layout.Root {
				t.Error("b2_config_refused: independent fixture recaptured ambient paths")
			}
			root, err := filepath.Rel(f.inputs.Getenv(runtimepath.AuthorityEnv), got.IssuerDirectory)
			if err != nil || !filepath.IsLocal(root) || root == "." {
				t.Error("b2_config_refused: authority escaped supplied snapshot")
			}
			if _, err := admissionstore.New(cfg.Path).ExistingAdhocConfig(t.Context(), cfg.Layout, f.inputs.Inputs); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("b2_config_refused: parent environment changed")
	}
}

func b2IssuerCommand(t *testing.T, f issuerProcessFixture) *exec.Cmd {
	t.Helper()
	return f.newCommand(t.Context(), "version")
}

// Two real instances exercise the issuer command factory concurrently, with the
// same owned input snapshot used by its in-process journal configuration.
func TestB2IssuerInputPair(t *testing.T) {
	before := os.Environ()
	base := b1ProcessInputs(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var commands [2]*exec.Cmd
	var expected [2]b1Observation
	var fixtures [2]issuerProcessFixture
	for i, label := range []string{"issuer-first", "issuer-second"} {
		inputs := fixtureEnvironment(fixtureInputs{base.Paths}, "GO_WEFT_B1_PAIR", label)
		inputs = fixtureEnvironment(inputs, "WEFT_API_TOKEN", "synthetic-"+label)
		inputs = inputs.WithEnv("GO_WEFT_B1_ABSENT", nil)
		if i == 1 {
			inputs = fixtureEnvironment(inputs, "GO_WEFT_B1_ABSENT", "")
		}
		fixtures[i] = newIssuerProcessFixture(t, "", true, inputs)
		fixtures[i].host = self
		fixtures[i].inputs = fixtureEnvironment(fixtures[i].inputs, "GO_WEFT_B1_ENV_PROBE", "1")
		commands[i] = fixtures[i].newCommand(t.Context(), "-test.run=^TestB1ChildEnvironmentProbe$")
		commands[i].Dir = t.TempDir()
		expected[i] = b1Expected(fixtures[i].inputs.Environ(), commands[i].Dir)
	}
	if fixtures[0].cfg.IssuerDirectory == fixtures[1].cfg.IssuerDirectory {
		t.Fatal("b2_issuer_refused: distinct fixtures share an authority")
	}
	b1AssertPair(t, before, base.WorkingDir, commands, expected)
}
