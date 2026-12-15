package verification

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

const compilerPolicy = "{tools: {go: {exact: go1.2.3}}}"

func TestVerificationToolProbeContract(t *testing.T) {
	bin := t.TempDir()
	input := environmentFixture(t, standalonePolicyPath, "{tools: {make: {exact: '4.3'}, go: {exact: go1.2.3}}}")
	t.Setenv("PATH", bin)
	t.Setenv("FIXTURE_PRIVATE", "hidden")
	expectRefusal(t, input, "missing_tool", "go")
	probe := "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$PWD\" != '" + input.Root + "' ] && [ \"$LC_ALL\" = C ] && [ \"$LANG\" = C ] && [ \"$PATH\" = '" + bin + "' ] && [ -z \"$FIXTURE_PRIVATE$HOME\" ] || exit 1\n"
	goProbe := probe + "[ \"$1\" = version ] && [ \"$GOWORK:$GOENV:$GOTOOLCHAIN:$GOPROXY:$GOSUMDB\" = off:off:path:off:off ] || exit 2\necho go version "
	for _, version := range []string{"go1.2.2", "go1.2.4"} {
		writeFile(t, filepath.Join(bin, "go"), goProbe+version+" system/arch\n")
		expectRefusal(t, input, "tool_version_mismatch", "go")
	}
	writeFile(t, filepath.Join(bin, "go"), goProbe+"go1.2.3 system/arch\n")
	expectRefusal(t, input, "missing_tool", "make")
	writeFile(t, filepath.Join(bin, "make"), probe+"[ \"$1\" = --version ] || exit 3\necho Fixture make 4.3\necho extra\n")
	expectCommands(t, input)
}

func TestVerificationToolUnverifiableRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"offline":   "[ \"$GOPROXY\" != off ] || exit 1\necho go version go1.2.3 system/arch",
		"timeout":   "/bin/sleep 6\necho go version go1.2.3 system/arch",
		"stderr":    "echo private >&2\necho go version go1.2.3 system/arch",
		"multiline": "echo go version go1.2.3 system/arch\necho extra",
		"malformed": "echo go version go1.2.3",
		"overflow":  "echo go version go1.2.3 system/arch\nprintf '%5000s' x",
		"denied":    "exit 1",
		"shadow":    "echo go version go1.2.3 system/arch",
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			input := environmentFixture(t, workflowPolicyPath, compilerPolicy)
			t.Setenv("PATH", bin)
			file := filepath.Join(bin, "go")
			if name == "shadow" {
				target := filepath.Join(input.Root, "go")
				if err := os.Symlink(target, file); err != nil {
					t.Fatal(err)
				}
				file = target
			}
			writeFile(t, file, "#!/bin/sh\n"+body+"\n")
			if name == "denied" {
				if err := os.Chmod(file, 0600); err != nil {
					t.Fatal(err)
				}
			}
			expectRefusal(t, input, "tool_unverifiable", "go")
		})
	}
}

func TestVerificationToolLandingEnvironment(t *testing.T) {
	input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
	writeFile(t, filepath.Join(input.Root, standalonePolicyPath), "verification: {commands: [[go, check]], environment: {required: [GOCACHE], tools: {go: {exact: go1.2.3}}}}\n")
	host, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", host)
	t.Setenv("GOCACHE", "outside")
	writeFile(t, filepath.Join(host, "go"), "#!/bin/sh\nexit 1\n")
	check := func(kind, item string) {
		t.Helper()
		result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
		var failure *EnvironmentError
		if !errors.As(err, &failure) || failure.Kind != kind || failure.Item != item || result.CheckSucceeded {
			t.Fatalf("expected %s for %s: %+v %v", kind, item, result, err)
		}
		if _, err := os.Stat(filepath.Join(input.Root, "marker")); !os.IsNotExist(err) {
			t.Fatalf("command ran: %v", err)
		}
	}
	input.LandingEnv = []string{"PATH=" + bin}
	check("missing_env", "GOCACHE")
	input.LandingEnv = []string{"GOCACHE=inside"}
	check("missing_tool", "go")
	input.LandingEnv = append(input.LandingEnv, "PATH="+bin)
	for _, version := range []string{"go1.2.2", "go1.2.3"} {
		writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\nif [ \"$1\" = version ]; then echo go version "+version+" system/arch; else [ \"$GOCACHE\" = inside ] && echo done > marker; fi\n")
		if version == "go1.2.2" {
			check("tool_version_mismatch", "go")
			continue
		}
		result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
		if _, statErr := os.Stat(filepath.Join(input.Root, "marker")); err != nil || !result.CheckSucceeded || len(result.Evidence) != 0 || statErr != nil {
			t.Fatalf("landing check: %+v %v %v", result, err, statErr)
		}
	}
}

type refusingObserver struct{ execproc.ProcessObserver }

func (refusingObserver) BeforeStart(context.Context, string) error {
	return &execproc.ProcessObservationError{Reason: "observer refused launch"}
}

func TestVerificationToolObserver(t *testing.T) {
	input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho go version go1.2.3 system/arch\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&BuildTestGate{}).Evaluate(ctx, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	ctx = execproc.WithProcessObserver(t.Context(), refusingObserver{})
	ctx = execproc.WithProcessIdentityProbe(ctx, struct{ execproc.ProcessIdentityProbe }{})
	var observation *execproc.ProcessObservationError
	if _, err := (&BuildTestGate{}).Evaluate(ctx, input); !errors.As(err, &observation) {
		t.Fatalf("lost observation failure: %v", err)
	}
}

func TestVerificationToolUnsafePath(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(bin, "probed")
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\n: > '"+marker+"'\necho go version go1.2.3 system/arch\n")
	for _, search := range []string{bin + string(filepath.ListSeparator), bin + string(filepath.ListSeparator) + ".", "." + string(filepath.ListSeparator) + bin} {
		input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
		t.Setenv("PATH", search)
		expectRefusal(t, input, "tool_unverifiable", "go")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unsafe search path reached probe: %v", err)
	}
}
