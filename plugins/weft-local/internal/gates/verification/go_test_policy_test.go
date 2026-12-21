package verification

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestVerificationGoTestPolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		policy    string
		wantCalls string
		wantError []string
	}{
		{
			name:      "valid_prefix",
			policy:    `verification: {go_test: [./check, test, "two words", ""]}`,
			wantCalls: "go <build><./...>\ncheck <test><two words><><-timeout=4m30s><-count=1><-v><./changed>\n",
		},
		{
			name:      "empty_list",
			policy:    `verification: {go_test: []}`,
			wantError: []string{"verification.go_test"},
		},
		{
			name:      "non_list",
			policy:    `verification: {go_test: check}`,
			wantError: []string{"verification.go_test"},
		},
		{
			name:      "non_string_element",
			policy:    `verification: {go_test: [./check, 42]}`,
			wantError: []string{"verification.go_test[1]"},
		},
		{
			name:      "blank_executable",
			policy:    `verification: {go_test: ["  ", test]}`,
			wantError: []string{"verification.go_test[0]"},
		},
		{
			name:      "nul_element",
			policy:    `verification: {go_test: [./check, "before\0after"]}`,
			wantError: []string{"verification.go_test[1]"},
		},
		{
			name:      "conflicting_keys",
			policy:    `verification: {commands: [[./check]], go_test: [./check, test]}`,
			wantError: []string{"verification.go_test", "commands"},
		},
		{
			name:      "unknown_key",
			policy:    `verification: {other: []}`,
			wantError: []string{"verification.other", "unknown key"},
		},
		{
			name:      "duplicate_key",
			policy:    `verification: {go_test: [./check], go_test: [./check, test]}`,
			wantError: []string{"verification.go_test", "duplicate key"},
		},
		{
			name:      "neither_key",
			policy:    `verification: {}`,
			wantCalls: "go <build><./...>\ngo <test><-timeout=4m30s><-count=1><-v><./changed>\n",
		},
		{
			name:      "caller_timeout_respected",
			policy:    `verification: {go_test: [./check, test, -timeout=5m], test_timeout: 15m}`,
			wantCalls: "go <build><./...>\ncheck <test><-timeout=5m><-count=1><-v><./changed>\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var root, base string
			if tc.wantCalls != "" {
				if runtime.GOOS == "windows" {
					t.Skip("command fixture requires a POSIX shell")
				}
				root, base = selectionRepo(t)
				writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
				bin := t.TempDir()
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("FIXTURE_LEASE_SECRET", "fixture")
				writeFile(t, filepath.Join(bin, "go"), `#!/bin/sh
[ "$FIXTURE_LEASE_SECRET" = fixture ] || exit 1
{ printf 'go '; printf '<%s>' "$@"; printf '\n'; } >> calls
`)
				writeFile(t, filepath.Join(root, "check"), `#!/bin/sh
[ -z "${FIXTURE_LEASE_SECRET+x}" ] && [ "$TZ" = UTC ] || exit 1
{ printf 'check '; printf '<%s>' "$@"; printf '\n'; } >> calls
`)
			} else {
				root = t.TempDir()
			}
			policyPath := filepath.Join(root, ".weft", "process.yaml")
			writeFile(t, policyPath, commandPolicyWorkflow+tc.policy+"\n")
			got, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if len(tc.wantError) > 0 {
				want := append([]string{"schema", policyPath}, tc.wantError...)
				for _, part := range want {
					if err == nil || !strings.Contains(err.Error(), part) {
						t.Fatalf("Evaluate() error = %v, want schema error containing %q", err, want)
					}
				}
				if tc.name != "unknown_key" && strings.Contains(err.Error(), "unknown key") {
					t.Fatalf("Evaluate() rejected a known key: %v", err)
				}
				return
			}
			if err != nil || !got.CheckSucceeded || len(got.Findings) != 0 {
				t.Fatalf("Evaluate() = %+v, %v, want successful checks", got, err)
			}
			calls, err := os.ReadFile(filepath.Join(root, "calls"))
			if err != nil || string(calls) != tc.wantCalls {
				t.Fatalf("command calls = %q, %v, want %q", calls, err, tc.wantCalls)
			}
		})
	}
}

const qualifiedPrefixPolicy = "verification: {go_test: [go, test, -count=1], test_timeout: 7s, environment: {required: [GOCACHE], tools: {go: {exact: go1.2.3}}}}\n"

// Keep the module in the base so a source edit selects exactly one package.
func prefixFixture(t *testing.T, change string) (VerificationInput, string) {
	t.Helper()
	root, ref := committedVerificationFixture(t)
	writeFile(t, filepath.Join(root, "go.mod"), "module fixture\n")
	writeFile(t, filepath.Join(root, "pkg", "code.go"), "package pkg\n")
	writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+qualifiedPrefixPolicy)
	runGit(t, root, "add", "-f", "go.mod", "pkg", workflowPolicyPath)
	runGit(t, root, "commit", "-m", "prefix base")
	ref.BaseCommit = selectionGit(t, root, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(root, change), "// result\n")
	runGit(t, root, "add", change)
	runGit(t, root, "commit", "-m", "delivery")
	ref.HeadCommit = selectionGit(t, root, "rev-parse", "HEAD")
	bin, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOCACHE", "cache-sentinel")
	t.Setenv("FIXTURE_OUTSIDE", "outside")
	prefixLauncher(t, bin, "go1.2.3", "exit 0")
	return VerificationInput{Root: root, BaseCommit: ref.BaseCommit, ResultRef: &ref}, bin
}

func prefixLauncher(t *testing.T, bin, version, body string) {
	t.Helper()
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho \"$*\" >> '"+filepath.Join(bin, "calls")+"'\nif [ \"$1\" = version ]; then echo go version "+version+" system/arch; exit 0; fi\n"+body+"\n")
}

func prefixCalls(t *testing.T, bin string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(bin, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func TestPrefixLauncherRefusal(t *testing.T) {
	input, bin := prefixFixture(t, "pkg/change.go")
	prefixLauncher(t, bin, "go1.2.4", "exit 0")
	expectRefusal(t, input, "tool_version_mismatch", "go")
	if got := prefixCalls(t, bin); got != "version\n" {
		t.Fatalf("unexpected calls %q", got)
	}
	t.Setenv("GOCACHE", "")
	expectRefusal(t, input, "missing_env", "GOCACHE")
	if got := prefixCalls(t, bin); got != "version\n" {
		t.Fatalf("unexpected calls %q", got)
	}
}

func TestPrefixLegacyFallback(t *testing.T) {
	input, bin := prefixFixture(t, "pkg/change.go")
	writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+"verification: {go_test: [go, test]}\n")
	runGit(t, input.Root, "commit", "-am", "legacy")
	input.ResultRef.HeadCommit = selectionGit(t, input.Root, "rev-parse", "HEAD")
	prefixLauncher(t, bin, "go1.2.4", `case "$1" in
 build) test "$FIXTURE_OUTSIDE" = outside ;;
 test) test -z "$FIXTURE_OUTSIDE" ;;
 esac`)
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !result.CheckSucceeded || len(result.Evidence) != 0 || result.EnvironmentSummary != "" || prefixCalls(t, bin) != "build ./...\ntest -timeout=4m30s -count=1 -v ./pkg\n" {
		t.Fatalf("legacy verdict %+v %v %q", result, err, prefixCalls(t, bin))
	}
	if err := CheckLandReceipt(t.Context(), *input.ResultRef, input.ResultRef.HeadCommit, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPrefixSchema(t *testing.T) {
	input, _ := prefixFixture(t, "note")
	if _, err := loadVerificationPolicy(input.Root); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"go_test: []", "go_test: [go, test], commands: [[check]]", "go_test: [go, test], test_timeout: 0s", "test_timeout: 2s"} {
		writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+"verification: {"+invalid+", environment: {required: [HOME]}}\n")
		if _, err := loadVerificationPolicy(input.Root); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	if _, err := compileStandalonePolicy(standalonePolicyPath, []byte(qualifiedPrefixPolicy)); err == nil {
		t.Fatal("accepted standalone prefix")
	}
	writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+qualifiedPrefixPolicy)
	if err := os.Remove(filepath.Join(input.Root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadVerificationPolicy(input.Root); err == nil {
		t.Fatal("accepted missing root module")
	}
}
