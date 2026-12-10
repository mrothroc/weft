package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAppInputsRefreshAcrossInvocations(t *testing.T) {
	root := characterizationAppIsolation(t)
	var previous runtimepath.ProcessInputs
	for n := 0; n < 2; n++ {
		home, cwd := t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Chdir(cwd)
		t.Setenv(runtimepath.Env, "")
		resolved, err := config.Resolve(root)
		if err != nil {
			t.Fatal(err)
		}
		a, err := NewWithContext(context.Background(), filepath.Join(root, ".weft", "quest.db"), root, resolved, nil, "", "", capability.New(), false, true, false)
		if err != nil {
			t.Fatal(err)
		}
		got := a.processInputs
		physical, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if got.Paths.Home != home || got.WorkingDir != physical {
			t.Fatal("App retained another invocation HOME/cwd")
		}
		layout, err := got.Paths.Layout()
		if err != nil {
			t.Fatal(err)
		}
		want, werr := runtimepath.Resolve("", home)
		if werr != nil {
			t.Fatal(werr)
		}
		if layout.Root != want.Root {
			t.Fatal("App used another runtime HOME")
		}
		if n > 0 && previous.Paths.Home == got.Paths.Home {
			t.Fatal("App cached snapshot")
		}
		previous = got
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppSuppliedProcessInputsRemainInvocationOwned(t *testing.T) {
	root := characterizationAppIsolation(t)
	first := runtimepath.CaptureProcess()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(runtimepath.AuthorityEnv, t.TempDir())
	t.Chdir(t.TempDir())
	resolved, err := config.Resolve(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewWithContext(context.Background(), filepath.Join(root, ".weft", "quest.db"), root, resolved, nil, "", "", capability.New(), false, true, false, first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	if a.processInputs.Paths.Home != first.Paths.Home || a.processInputs.WorkingDir != first.WorkingDir || a.processInputs.Paths.AuthorityDir != first.Paths.AuthorityDir {
		t.Fatal("supplied invocation recaptured ambient inputs")
	}
	if len(a.MCPTools()) == 0 {
		t.Fatal("MCP composition did not publish tools")
	}
	if len(first.Paths.Environment) > 0 {
		before := a.processInputs.Environ()[0]
		first.Paths.Environment[0] = "changed"
		if a.processInputs.Environ()[0] != before {
			t.Fatal("App aliases caller's input environment")
		}
	}
}
