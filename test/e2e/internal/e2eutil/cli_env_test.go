package e2eutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/workerscope"
)

// envValue returns the value of key in an env slice and whether it is present.
func envValue(env []string, key string) (string, bool) {
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// TestCLIEnvPassesSystemRootThrough pins the minimal CLI environment against
// synthetic lookups, so it runs on every OS and never consults the host
// environment. SystemRoot must survive to a Windows subprocess, and must stay
// ABSENT (not present-but-empty) when the ambient environment does not set it.
func TestCLIEnvPassesSystemRootThrough(t *testing.T) {
	tests := []struct {
		name       string
		ambient    map[string]string
		wantPath   string
		wantSystem bool
	}{
		{
			name:       "system root present",
			ambient:    map[string]string{"PATH": "/usr/bin", "SystemRoot": `C:\Windows`},
			wantPath:   "/usr/bin",
			wantSystem: true,
		},
		{
			name:       "system root absent",
			ambient:    map[string]string{"PATH": "/usr/bin"},
			wantPath:   "/usr/bin",
			wantSystem: false,
		},
		{
			name:       "system root explicitly empty",
			ambient:    map[string]string{"PATH": "/usr/bin", "SystemRoot": ""},
			wantPath:   "/usr/bin",
			wantSystem: true,
		},
		{
			// PATH is emitted unconditionally, as empty when unset: dropping the
			// entry entirely would change behaviour outside this change.
			name:       "path absent still present as empty",
			ambient:    map[string]string{"SystemRoot": `C:\Windows`},
			wantPath:   "",
			wantSystem: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(key string) (string, bool) {
				v, ok := tc.ambient[key]
				return v, ok
			}
			env := cliEnv(lookup, "/tmp/test.db", "/tmp/home")

			if got, ok := envValue(env, "SystemRoot"); tc.wantSystem {
				if !ok {
					t.Fatalf("SystemRoot missing from env %v", env)
				}
				want := tc.ambient["SystemRoot"]
				if got != want {
					t.Fatalf("SystemRoot = %q, want %q", got, want)
				}
			} else if ok {
				t.Fatalf("SystemRoot present as %q, want absent from env %v", got, env)
			}

			// The always-present vars: PATH is present even when the ambient
			// environment does not define it.
			for key, want := range map[string]string{
				"WEFT_DB":          "/tmp/test.db",
				"HOME":             "/tmp/home",
				"PATH":             tc.wantPath,
				"WEFT_NO_KEYCHAIN": "1",
			} {
				got, ok := envValue(env, key)
				if !ok || got != want {
					t.Fatalf("%s = %q, %v; want %q present in %v", key, got, ok, want, env)
				}
			}
		})
	}
	t.Run("worker harness state", testWorkerChildEnvironmentsCarryHarnessState)
	t.Run("setup failure diagnostics", testMustRunCLIFailure)
}

func testMustRunCLIFailure(t *testing.T) {
	const assertionChild = "weft-assert-setup"
	const CLIChild = "weft-fail-setup"
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testArg := "-test.run=^TestCLIEnvPassesSystemRootThrough$/^setup_failure_diagnostics$"
	cliArgs := []string{testArg, "--", CLIChild, "fixture project"}
	switch {
	case slices.Contains(os.Args, CLIChild):
		_, _ = fmt.Fprintln(os.Stdout, "partial create output")
		_, _ = fmt.Fprintln(os.Stderr, "fixture rejected project creation")
		os.Exit(23)
	case slices.Contains(os.Args, assertionChild):
		BinaryPath = binary
		MustRunCLI(t, TestDB(t), cliArgs...)
		t.Fatal("setup helper returned after command failure")
	}

	// Observe Fatalf in a child test so the parent can check its diagnostic.
	cmd := exec.Command(binary, testArg, "--", assertionChild)
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("expected the child test to fail, got %v\n%s", err, output)
	}
	for _, want := range []string{
		fmt.Sprintf("argv=%q", append([]string{binary}, cliArgs...)),
		"exit status 23",
		`stderr: "fixture rejected project creation\n"`,
		`stdout: "partial create output\n"`,
	} {
		if !strings.Contains(string(output), want) {
			t.Errorf("diagnostic missing %q\n%s", want, output)
		}
	}
	if strings.Contains(string(output), "setup helper returned after command failure") {
		t.Errorf("setup continued after command failure\n%s", output)
	}
}

func TestExtractIDTopLevelJSONAndLegacyText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
		want   string
	}{
		{"metadata first", `{"_meta":{"serving_plugin":{"id":"weft-local"}},"id":"entity"}`, "entity"},
		{"metadata last", `{"id":"entity","_meta":{"serving_plugin":{"id":"weft-local"}}}`, "entity"},
		{"nested id first", `{"nested":{"id":"other"},"id":"entity"}`, "entity"},
		{"pretty JSON", " \n{\n  \"id\": \"entity\"\n}\n", "entity"},
		{"escaped id", `{"id":"entity\u002dx"}`, "entity-x"},
		{"unused large number", `{"n":1e1000,"id":"entity"}`, "entity"},
		{"legacy text", "Created entity\nID:          entity\n", "entity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractID(t, tc.output); got != tc.want {
				t.Fatalf("ExtractID = %q, want %q", got, tc.want)
			}
		})
	}
}

func testWorkerChildEnvironmentsCarryHarnessState(t *testing.T) {
	const scope = "123456789abcdef0123456789abcdef0"
	t.Setenv("GO_WEFT_TEST_WORKER_SCOPE", scope)
	// A redirected guard key never reaches a child: it carries the receipt this
	// process started with.
	t.Setenv("GO_WEFT_TEST_WORKER_GUARD", "/fixture/redirected")
	t.Setenv("WEFT_WORKER_KEYCHAIN", "off")
	for _, env := range [][]string{
		workerCLIEnv("/fixture/test.db", "/fixture/home"),
		BuildTestEnv("/fixture/home", "/fixture/test.db"),
	} {
		for _, want := range [][2]string{
			{"GO_WEFT_TEST_WORKER_SCOPE", scope},
			{"GO_WEFT_TEST_WORKER_GUARD", workerscope.Receipt()},
			{"WEFT_WORKER_KEYCHAIN", "off"},
		} {
			if got, _ := envValue(env, want[0]); got != want[1] {
				t.Errorf("%s = %q, want %q", want[0], got, want[1])
			}
		}
	}
}
