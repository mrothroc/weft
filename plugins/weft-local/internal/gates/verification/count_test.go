package verification

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestGateOwnedTestCount(t *testing.T) {
	for _, key := range []string{"-count", "--count", "-test.count", "--test.count"} {
		for _, flag := range [][]string{{key, "1"}, {key + "=3"}} {
			prefix := append([]string{"go", "test"}, flag...)
			prefix = append(prefix, "-run", "TestOne")
			want := append(slices.Clone(prefix[1:]), "-timeout=4m30s", "-v", "./pkg")
			_, got := goTestCommand(prefix, []string{"./pkg"}, 5*time.Minute)
			if !slices.Equal(got, want) {
				t.Errorf("explicit count: got %q, want %q", got, want)
			}
		}
	}
	for _, prefix := range [][]string{nil, {"go", "run", "./wrapper", "--", "test"}, {"go", "test", "-run=counter"}} {
		_, args := goTestCommand(prefix, []string{"./..."}, 5*time.Minute)
		want := []string{"-timeout=4m30s", "-count=1", "-v", "./..."}
		if len(args) < 4 || !slices.Equal(args[len(args)-4:], want) {
			t.Errorf("missing uncached test suffix: %q", args)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	t.Run("qualified prefix", func(t *testing.T) {
		input, bin := prefixFixture(t, "pkg/change.go")
		policy := strings.Replace(qualifiedPrefixPolicy, ", -count=1", "", 1)
		writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+policy)
		runGit(t, input.Root, "commit", "-am", "use default count")
		input.ResultRef.HeadCommit = selectionGit(t, input.Root, "rev-parse", "HEAD")
		result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
		if err != nil || !result.CheckSucceeded || !strings.HasSuffix(prefixCalls(t, bin), "test -timeout=6.3s -count=1 -v ./pkg\n") {
			t.Fatalf("qualified calls=%q result=%+v err=%v", prefixCalls(t, bin), result, err)
		}
	})
	root, base := baseComparisonSharedFailure(t)
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var calls int
	g := BuildTestGate{testRunner: func(_ context.Context, spec execproc.Spec) execproc.Result {
		if spec.Args[0] == "build" {
			return execproc.Result{Class: execproc.Success}
		}
		calls++
		if len(spec.Args) != 5 || !slices.Equal(spec.Args[1:len(spec.Args)-1], []string{"-timeout=4m30s", "-count=1", "-v"}) {
			t.Errorf("launch %d: %q", calls, spec.Args)
		}
		return execproc.Result{Class: execproc.ExitError, ExitCode: 1, Err: errors.New("exit"), Stdout: "=== RUN   TestFixture\n--- FAIL: TestFixture (0.00s)\nFAIL\tfixture/pkg\t0.01s\n"}
	}}
	input := VerificationInput{Root: root, BaseCommit: base}
	if _, err := g.Evaluate(t.Context(), input); err != nil || calls != 2 {
		t.Fatalf("candidate/base calls=%d err=%v", calls, err)
	}
	input.LandingEnv = os.Environ()
	if _, err := g.Evaluate(t.Context(), input); err != nil || calls != 3 {
		t.Fatalf("landing calls=%d err=%v", calls, err)
	}
}

func TestDeclaredTestArgvUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	for _, name := range []string{"go", "wrapper"} {
		writeFile(t, filepath.Join(bin, name), "#!/bin/sh\nprintf '<%s>' \"$@\" >> calls\n")
	}
	writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {commands: [[go, test, ./...], [wrapper, test, 'two words']]}\n")
	for _, env := range [][]string{nil, os.Environ()} {
		ev, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, LandingEnv: env})
		if err != nil || !ev.CheckSucceeded {
			t.Fatalf("%+v %v", ev, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil || string(data) != "<test><./...><test><two words><test><./...><test><two words>" {
		t.Fatalf("declared argv changed: %s %v", data, err)
	}
}
