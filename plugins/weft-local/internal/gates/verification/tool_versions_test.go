package verification

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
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

// expectRefusalCode is expectRefusal plus the fixed reason code the refusal
// must name. The description shape is the contract: every tool refusal carries
// "tool_unverifiable: <tool> (<code>)" and nothing else.
func expectRefusalCode(t *testing.T, input VerificationInput, kind, item, code string) {
	t.Helper()
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !result.Blocked || result.CheckSucceeded || len(result.Evidence) != 0 || len(result.Findings) != 1 {
		t.Fatalf("want blocking %s for %s (%s), got %+v, %v", kind, item, code, result, err)
	}
	f := result.Findings[0]
	want := kind + ": " + item + " (" + code + ")"
	if f.Category != kind || f.Message != want || f.ActionClass != "HUMAN_DECISION" || f.Severity != "HIGH" {
		t.Fatalf("wrong refusal: got %+v, want %q", f, want)
	}
	if _, err := os.Stat(filepath.Join(input.Root, "marker")); !os.IsNotExist(err) {
		t.Fatalf("command ran before refusal: %v", err)
	}
}

func TestVerificationToolUnverifiableRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ body, code string }{
		"offline":   {"[ \"$GOPROXY\" != off ] || exit 1\necho go version go1.2.3 system/arch", "exit_status"},
		"timeout":   {"/bin/sleep 6\necho go version go1.2.3 system/arch", "timeout"},
		"stderr":    {"echo private >&2\necho go version go1.2.3 system/arch", "stderr"},
		"multiline": {"echo go version go1.2.3 system/arch\necho extra", "unparseable"},
		"malformed": {"echo go version go1.2.3", "unparseable"},
		"overflow":  {"echo go version go1.2.3 system/arch\nprintf '%5000s' x", "truncated"},
		"denied":    {"exit 1", "not_executable"},
		"shadow":    {"echo go version go1.2.3 system/arch", "target_inside_workspace"},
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
			writeFile(t, file, "#!/bin/sh\n"+tc.body+"\n")
			if name == "denied" {
				if err := os.Chmod(file, 0600); err != nil {
					t.Fatal(err)
				}
			}
			expectRefusalCode(t, input, "tool_unverifiable", "go", tc.code)
		})
	}
}

// TestVerificationToolProbeFailed reaches the probe with a regular, executable
// file that is not a valid executable image. The process cannot start, so the
// refusal names the generic start-failure class rather than a timeout or exit.
func TestVerificationToolProbeFailed(t *testing.T) {
	bin := t.TempDir()
	input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
	writeFile(t, filepath.Join(bin, "go"), "not an executable image\n")
	t.Setenv("PATH", bin)
	expectRefusalCode(t, input, "tool_unverifiable", "go", "probe_failed")
}

func TestVerificationToolResolveRefusals(t *testing.T) {
	t.Run("dir_inside_workspace", func(t *testing.T) {
		input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
		inside := filepath.Join(input.Root, "tools")
		writeFile(t, filepath.Join(inside, "go"), "#!/bin/sh\necho go version go1.2.3 system/arch\n")
		t.Setenv("PATH", inside)
		expectRefusalCode(t, input, "tool_unverifiable", "go", "dir_inside_workspace")
	})
	t.Run("lstat_failed", func(t *testing.T) {
		input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
		file := filepath.Join(t.TempDir(), "not-a-directory")
		writeFile(t, file, "regular file\n")
		t.Setenv("PATH", file)
		expectRefusalCode(t, input, "tool_unverifiable", "go", "lstat_failed")
	})
	t.Run("target_unresolvable", func(t *testing.T) {
		input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
		bin := t.TempDir()
		if err := os.Symlink(filepath.Join(t.TempDir(), "missing-go"), filepath.Join(bin, "go")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		expectRefusalCode(t, input, "tool_unverifiable", "go", "target_unresolvable")
	})
}

// TestResolveToolReasonCodes covers the resolve branches that a managed
// evaluation cannot reach because an earlier guard fires first.
func TestResolveToolReasonCodes(t *testing.T) {
	if _, err := resolveTool(filepath.Join(t.TempDir(), "missing-root"), t.TempDir(), "go"); err == nil || err.Error() != "tool_unverifiable: go (workspace_unresolvable)" {
		t.Fatalf("workspace_unresolvable: got %v", err)
	}
	root := t.TempDir()
	dangling := filepath.Join(root, "dangling-dir")
	if err := os.Symlink(filepath.Join(root, "no-such-target"), dangling); err != nil {
		t.Fatal(err)
	}
	// Lstat inspects the final component without following it, so a dangling
	// directory symlink survives the candidate check and fails EvalSymlinks.
	if _, err := resolveTool(t.TempDir(), dangling, "."); err == nil || err.Error() != "tool_unverifiable: . (dir_unresolvable)" {
		t.Fatalf("dir_unresolvable: got %v", err)
	}
}

// TestProbeVersionContextEnded is the equivalent-path test for the one probe
// branch a managed evaluation masks: check returns its own context error before
// a probe context that ends is ever observable.
func TestProbeVersionContextEnded(t *testing.T) {
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho go version go1.2.3 system/arch\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := probeVersion(ctx, "go", filepath.Join(bin, "go"), bin, gatecache.Paths{}); err == nil || err.Error() != "tool_unverifiable: go (context_ended)" {
		t.Fatalf("context_ended: got %v", err)
	}
}

// TestVerificationToolRefusalHidesSecrets proves the coded description and the
// gate's log line carry the tool and reason only, never a path or tool output.
func TestVerificationToolRefusalHidesSecrets(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "private-token")
	bin := t.TempDir()
	input := environmentFixture(t, standalonePolicyPath, compilerPolicy)
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho "+secret+" >&2\necho go version go1.2.3 system/arch\n")
	t.Setenv("PATH", bin)

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !result.Blocked || len(result.Findings) != 1 {
		t.Fatalf("want one refusal, got %+v, %v", result, err)
	}
	description := result.Findings[0].Message
	if description != "tool_unverifiable: go (stderr)" {
		t.Fatalf("description = %q", description)
	}
	logLine := logs.String()
	if !strings.Contains(logLine, `"tool":"go"`) || !strings.Contains(logLine, `"reason":"stderr"`) {
		t.Fatalf("log line missing tool/reason: %q", logLine)
	}
	for label, text := range map[string]string{"description": description, "log line": logLine} {
		if strings.Contains(text, secret) || strings.Contains(text, bin) || strings.Contains(text, "go version go1.2.3") {
			t.Fatalf("%s disclosed a path or tool output: %q", label, text)
		}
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
		expectRefusalCode(t, input, "tool_unverifiable", "go", "search_path_unsafe")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unsafe search path reached probe: %v", err)
	}
}
