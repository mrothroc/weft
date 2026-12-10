//go:build unix

package enrollmenttest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type Fixture struct {
	Root   string
	Inputs Inputs
}

func (f *Fixture) Setenv(key, value string) {
	f.Inputs = WithEnvironment(f.Inputs, key, value)
}

func NewFixture(t *testing.T, base ...Inputs) Fixture {
	Inputs := inputsOrCapture(base)
	t.Helper()
	physical := func(path string) string {
		if e := os.Chmod(path, 0700); e != nil {
			t.Fatal(e)
		}
		p, e := filepath.EvalSymlinks(path)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	home := physical(t.TempDir())
	Inputs = WithEnvironment(Inputs, "HOME", home)
	Inputs = WithEnvironment(Inputs, "USERPROFILE", home)
	Inputs = WithEnvironment(Inputs, "WEFT_HOME", filepath.Join(home, ".weft"))
	Inputs = WithEnvironment(Inputs, "WEFT_DB", "")
	for _, name := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_AUTH_TOKEN_PATH", "WEFT_TENANT_ID", "WEFT_WORKER_CREDENTIAL"} {
		Inputs = WithEnvironment(Inputs, name, "")
	}
	Inputs = WithEnvironment(Inputs, "WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cold-cache"))
	Inputs = WithEnvironment(Inputs, runtimepath.AuthorityEnv, physical(t.TempDir()))
	Inputs = WithEnvironment(Inputs, runtimepath.Env, physical(t.TempDir()))
	return Fixture{Root: physical(t.TempDir()), Inputs: Inputs}
}

func Config(t *testing.T, Inputs Inputs, Root string, newStore func(string) *admissionstore.Store) adhoclease.Config {
	t.Helper()
	layout, e := Inputs.Layout()
	if e != nil {
		t.Fatal(e)
	}
	cfg, e := newStore(filepath.Join(Root, ".weft", "daemon.db")).AdhocConfig(t.Context(), layout, Inputs.Inputs)
	if e != nil {
		t.Fatal(e)
	}
	return cfg
}

func (f Fixture) Seed(t *testing.T, newStore func(string) *admissionstore.Store) adhoclease.Config {
	t.Helper()
	if e := newStore(filepath.Join(f.Root, ".weft", "daemon.db")).Initialize(t.Context()); e != nil {
		t.Fatal(e)
	}
	cfg := Config(t, f.Inputs, f.Root, newStore)
	s, e := adhoclease.Open(t.Context(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	return cfg
}

func Child(t *testing.T, Inputs Inputs, marker string, args ...string) *exec.Cmd {
	t.Helper()
	// An explicit private overlay is the whole child; resolving the shared
	// default driver would build and verify an executable this call discards.
	self := ""
	if override := Inputs.Getenv("GO_WEFT_ENROLL_TEST_BINARY"); override != "" {
		self = cliartifact.RequiredCLIOverride(t, override)
	} else {
		path, err := cliartifact.CLIExecutable()
		if err != nil {
			t.Fatal(err)
		}
		self = path
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	// #nosec G702 -- Re-exec the current Go test binary or its private overlay build, without a shell.
	cmd := exec.CommandContext(ctx, self, append([]string{"-test.run=^TestAdhocEnrollProcess$", "--", marker}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = Inputs.Environ()
	return cmd
}

func (f Fixture) Invoke(t *testing.T, args ...string) ([]byte, []byte, error) {
	t.Helper()
	cmd := Child(t, f.Inputs, "enroll-cli", append([]string{"adhoc", "enroll", "--root", f.Root, "--json"}, args...)...)
	var out, diagnostic bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &diagnostic
	err := cmd.Run()
	return out.Bytes(), diagnostic.Bytes(), err
}

func (f Fixture) Enroll(t *testing.T, args ...string) Result {
	t.Helper()
	out, diag, e := f.Invoke(t, args...)
	return ResultFromOutput(t, f.Root, out, diag, e)
}
