package verification

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestBuildTestGateNestedModuleFromOwnRoot(t *testing.T) {
	for name, work := range map[string]string{"root_work": "go 1.24.0\nuse .\n", "no_work": ""} {
		t.Run(name, func(t *testing.T) {
			root, _ := selectionOutsideModules(t, work, "tool")
			dir := filepath.Join(root, "tool")
			t.Setenv("GOWORK", "auto")
			writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {go_test: [./must-not-run], test_timeout: 2m}\n")
			selectionFailingTest(t, dir, "untouched", "bad_test.go")
			base := selectionCommit(t, root)
			for _, pkg := range []string{".", "sub"} {
				writeFile(t, filepath.Join(dir, pkg, "x_test.go"), `package x
import("testing";"os")
func TestRun(t *testing.T){
if os.Getenv("GOWORK")!="off"{t.Fatal("workspace")}
if err:=os.WriteFile("ran",nil,0600);err!=nil{t.Fatal(err)}
}`)
			}
			writeFile(t, filepath.Join(dir, "sub", "x.go"), "package x\n")
			calls := 0
			g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
				calls++
				want := []string{"test", "-mod=readonly", "-timeout=" + goTestPerBinaryTimeout(s.Timeout).String(), "-count=1", "-v", ".", "./sub"}
				if s.Dir != dir || filepath.Base(s.Binary) != "go" || !s.ReplaceEnv || !slices.Contains(s.Env, "PWD="+dir) || !slices.Contains(s.Env, "GOPROXY=off") || s.Timeout <= 0 || s.Timeout > 2*time.Minute || !slices.Equal(s.Args, want) {
					t.Fatalf("bad launch %s %v %v", s.Dir, s.Args, s.Timeout)
				}
				return execproc.Run(ctx, s)
			}}
			ev, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if err != nil || !ev.CheckSucceeded || ev.Blocked || len(ev.Findings) != 0 || calls != 1 {
				t.Fatalf("calls=%d %+v %v", calls, ev, err)
			}
			for _, p := range []string{"ran", "sub/ran"} {
				if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestBuildTestGateNestedFailureRejectsWithoutBase(t *testing.T) {
	root, _ := selectionOutsideModules(t, "", "tool")
	selectionFailingTest(t, root, "tool", "bad_test.go")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "tool/x.go"), "package tool\n")
	g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
		if s.Dir != filepath.Join(root, "tool") {
			t.Fatal("unexpected base rerun")
		}
		return execproc.Run(ctx, s)
	}}
	ev, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil || !ev.Blocked || ev.DegradedSummary != "" || len(ev.Evidence) > 0 || len(ev.Findings) != 1 || !isCorrectnessFailure(ev.Findings[0]) || !strings.Contains(ev.Findings[0].Message, "dirty-selection-marker") {
		t.Fatal(ev, err)
	}
}

func TestBuildTestGateNestedCacheMissIsEnvironment(t *testing.T) {
	root, _ := selectionOutsideModules(t, "", "tool")
	t.Setenv("GOMODCACHE", t.TempDir())
	writeFile(t, filepath.Join(root, "tool/go.mod"), "module example.invalid/tool\n\ngo 1.24.0\nrequire golang.org/x/mod v0.29.0\n")
	writeFile(t, filepath.Join(root, "tool/go.sum"), `golang.org/x/mod v0.29.0 h1:HV8lRxZC4l2cr3Zq1LvtOsi/ThTgWnUk/y64QSs8GwA=
golang.org/x/mod v0.29.0/go.mod h1:NyhrlYXJ2H4eJiRy/WDBO6HMqZQ6q9nk4JzS3NuCK+w=
`)
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "tool/x_test.go"), "package tool\nimport _ \"golang.org/x/mod/semver\"\n")
	ev, err := new(BuildTestGate).Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil || !ev.Blocked || len(ev.Findings) != 1 || ev.Findings[0].Category != "environment" || ev.Findings[0].ActionClass != "HUMAN_DECISION" || !strings.Contains(ev.BlockReason(), "module_cache_missing") || len(ev.Evidence) > 0 {
		t.Fatal(ev, err)
	}
}

func TestPrefixReceiptRecordsEveryInvocation(t *testing.T) {
	in, _ := prefixFixture(t, "pkg/change.go")
	for _, dir := range []string{"b", "a"} {
		writeFile(t, filepath.Join(in.Root, dir, "go.mod"), "module example.org/"+dir+"\n")
		writeFile(t, filepath.Join(in.Root, dir, "x.go"), "package x\n")
	}
	in.ResultRef.HeadCommit = selectionCommit(t, in.Root)
	ev, err := new(BuildTestGate).Evaluate(t.Context(), in)
	if err != nil || !ev.CheckSucceeded {
		t.Fatal(ev, err)
	}
	data, err := DecodeReceipt(ev.Evidence)
	if err != nil || data.Version != 3 || data.Build == nil {
		t.Fatal(data, err)
	}
	rows := data.Build.Invocations
	if len(rows) != 3 {
		t.Fatal(string(ev.Evidence))
	}
	for i, d := range []string{"a", "b", "."} {
		pkg := "./..."
		if d == "." {
			pkg = "./pkg"
		}
		if rows[i].Dir != d || !slices.Equal(rows[i].Packages, []string{pkg}) || rows[i].RC == nil || *rows[i].RC != 0 {
			t.Fatal(rows)
		}
	}
	for _, invalid := range []string{`"dir":"../a"`, `"dir":"b"`, `"dir":"/a"`, `"dir":null`} {
		raw := strings.Replace(string(ev.Evidence), `"dir":"a"`, invalid, 1)
		if err := CheckLandReceipt(t.Context(), *in.ResultRef, in.ResultRef.HeadCommit, []byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	if err := CheckLandReceipt(t.Context(), *in.ResultRef, in.ResultRef.HeadCommit, ev.Evidence); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"invocation_count":2`, `"test_rc":0,"invocation_count":3`, `"invocation_count":null`} {
		raw := strings.Replace(string(ev.Evidence), `"invocation_count":3`, bad, 1)
		if _, err := DecodeReceipt([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestNestedLandingUsesPreparedRoot(t *testing.T) {
	root, base := selectionOutsideModules(t, "go 1.24.0\nuse .\n", "tool")
	in := VerificationInput{Root: root, BaseCommit: base, LandingEnv: append(declaredCommandEnvironment(root), "LANDING=yes")}
	file := filepath.Join(root, "tool/x_test.go")
	writeFile(t, file, `package tool
import("testing";"os")
func TestLanding(t *testing.T){
if os.Getenv("LANDING")!="yes"||os.Getenv("GOWORK")!="off"{t.Fatal("environment")}
}`)
	g := new(BuildTestGate)
	ev, err := g.Evaluate(t.Context(), in)
	if err != nil || !ev.CheckSucceeded {
		t.Fatal(ev, err)
	}
	selectionFailingTest(t, root, "tool", "x_test.go")
	ev, err = g.Evaluate(t.Context(), in)
	if err != nil || !ev.DirectFailure || ev.CheckSucceeded {
		t.Fatal(ev, err)
	}
	if err := os.Remove(filepath.Join(root, "tool/go.mod")); err != nil {
		t.Fatal(err)
	}
	ev, err = g.Evaluate(t.Context(), in)
	var failure *EnvironmentError
	if !errors.As(err, &failure) || failure.Kind != unresolvedKind || ev.DirectFailure {
		t.Fatal(ev, err)
	}
}

func TestNestedPlanSharesDeadline(t *testing.T) {
	root, _ := selectionOutsideModules(t, "", "tool")
	plan := testPlan{{"tool", []string{"."}}, {".", []string{"./changed"}}}
	synctest.Test(t, func(t *testing.T) {
		phase, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		end, _ := phase.Deadline()
		time.Sleep(2 * time.Second)
		var limits []time.Duration
		g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
			limits = append(limits, s.Timeout)
			if !slices.Contains(s.Args, "-timeout="+goTestPerBinaryTimeout(s.Timeout).String()) {
				t.Fatal(s.Args)
			}
			if len(limits) == 1 {
				time.Sleep(3 * time.Second)
			} else {
				time.Sleep(5 * time.Second)
			}
			return execproc.Result{Class: execproc.Success}
		}}
		ev, err := g.runPlan(t.Context(), phase, end, VerificationInput{Root: root}, Policy{}, nil, nil, plan, 10*time.Second, &ReceiptBuild{})
		if err != nil || !ev.Blocked || ev.TimeoutSummary == "" || !slices.Equal(limits, []time.Duration{8 * time.Second, 5 * time.Second}) {
			t.Fatal(ev, err, limits)
		}
	})
}

func TestNestedCacheMissRequiresLoaderFailure(t *testing.T) {
	raw := execproc.Result{Class: execproc.ExitError, ExitCode: 1, Err: errors.New("failed"), StderrComplete: true, Stderr: "# example.org/a\nx.go:2:1: module lookup disabled by GOPROXY=off\n", Stdout: "FAIL\texample.org/a [setup failed]\nFAIL\n"}
	if !cacheMiss(raw) {
		t.Fatal("missed setup failure")
	}
	for _, extra := range []string{"--- FAIL: TestReal (0.00s)\n", "FAIL\texample.org/b [build failed]\n", "FAIL\texample.org/b [setup failed]\n"} {
		mixed := raw
		mixed.Stdout += extra
		if cacheMiss(mixed) {
			t.Fatal(extra)
		}
	}
	raw.StderrTruncated = true
	if cacheMiss(raw) {
		t.Fatal("accepted partial error")
	}
}

func TestNestedConsumerReport(t *testing.T) {
	in := binaryFixture(t, consumerPolicy)
	writeFile(t, filepath.Join(in.Root, "tool/go.mod"), "module example.org/tool\ngo 1.24\n")
	writeFile(t, filepath.Join(in.Root, "tool/x.go"), "package tool\n")
	in.BaseCommit = selectionCommit(t, in.Root)
	writeFile(t, filepath.Join(in.Root, "tool/x.go"), "package tool\nconst A=1\n")
	writeFile(t, filepath.Join(in.Root, "a/data"), "run consumer")
	ev, err := new(BuildTestGate).Evaluate(t.Context(), in)
	var report consumerReport
	if err != nil || !ev.CheckSucceeded || json.Unmarshal(ev.Evidence, &report) != nil || report.Total != 1 || !slices.Equal(report.Packages, []string{"./tool"}) || len(report.Invocations) != 1 || report.Invocations[0].Dir != "tool" || len(report.Rules[0].Events) != 2 {
		t.Fatal(ev, err)
	}
	if _, err := DecodeReceipt(ev.Evidence); err == nil {
		t.Fatal("accepted consumer report")
	}
}
