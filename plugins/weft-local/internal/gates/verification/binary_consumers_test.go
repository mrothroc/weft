package verification

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

const consumerPolicy = `verification:
  test_timeout: 3m
  binary_consumers:
    build: [go, build, -o, ignored/app, ./a]
    rules:
      - paths: [a/, daemon/]
        package: ./b
        run: '^TestBinary$'
        min_remaining: 2s
`
const fixtureProgram = `package main
import "fmt"
func main(){fmt.Print("old")}
`

func binaryFixture(t *testing.T, policy string) VerificationInput {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod":             "module example.org/binary\n\ngo 1.24\n",
		".gitignore":         "ignored/\n",
		".weft/process.yaml": commandPolicyWorkflow + policy,
		"a/main.go":          fixtureProgram,
		"c/c.go":             "package c\n",
		"b/b_test.go": `package b
import("os";"os/exec";"testing")
func TestBinary(t *testing.T){
cmd:=exec.Command("go","build","-o","ignored/second","./a")
cmd.Dir=".."
if out,err:=cmd.CombinedOutput();err!=nil{t.Fatalf("build: %s %v",out,err)}
got:=""
for _,file:=range []string{"app","second"}{
out,err:=exec.Command("../ignored/"+file).Output();if err!=nil{t.Fatal(err)}
got+=string(out)
}
if err:=os.WriteFile("../ignored/seen",[]byte(got),0600);err!=nil{t.Fatal(err)}
if got!="oldold"{t.Fatal("binary-regression",got)}
}
`,
	} {
		writeFile(t, filepath.Join(root, name), body)
	}
	selectionGit(t, root, "init", "-q")
	return VerificationInput{Root: root, BaseCommit: selectionCommit(t, root)}
}

func fixtureGo(t *testing.T, root string, env []string, fail bool, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir, cmd.Env = root, env
	out, err := cmd.CombinedOutput()
	if (err != nil) != fail {
		t.Fatalf("go %v: %s %v", args, out, err)
	}
	return string(out)
}

func changeA(t *testing.T, in VerificationInput) {
	writeFile(t, filepath.Join(in.Root, "a/main.go"), strings.Replace(fixtureProgram, "old", "new", 1))
}

func requireBinaryFailure(t *testing.T, in VerificationInput) {
	t.Helper()
	ev, err := new(BuildTestGate).Evaluate(t.Context(), in)
	got, _ := os.ReadFile(filepath.Join(in.Root, "ignored/seen"))
	if err != nil || !ev.Blocked || ev.CheckSucceeded || string(got) != "newnew" || !strings.Contains(fmt.Sprint(ev.Findings), "binary-regression") {
		t.Fatalf("want B rejection after fresh build, got %q %+v err=%v", got, ev, err)
	}
}

func TestVerificationSelectsDeclaredBinaryConsumersOfChangedPackages(t *testing.T) {
	t.Run("match", func(t *testing.T) {
		base := binaryFixture(t, "verification: {test_timeout: 3m}\n")
		deps := fixtureGo(t, base.Root, nil, false, "list", "-deps", "-test", "./b")
		if slices.Contains(strings.Fields(deps), "example.org/binary/a") {
			t.Fatal("B depends on A")
		}
		changeA(t, base)
		ev, err := new(BuildTestGate).Evaluate(t.Context(), base)
		pkgs, e := changedGoPackages(t.Context(), base.Root, base.BaseCommit)
		if err != nil || e != nil || !ev.CheckSucceeded || !slices.Equal(pkgs, []string{"./a"}) {
			t.Fatal(ev, err, pkgs, e)
		}
		fixtureGo(t, base.Root, nil, false, "build", "-o", "ignored/app", "./a")
		out := fixtureGo(t, base.Root, nil, true, "test", "-count=1", "./b")
		if !strings.Contains(out, "binary-regression newnew") {
			t.Fatal(out)
		}
		t.Log("ordinary gate passed ./a alone. Fresh B failed:", out)
		in := binaryFixture(t, consumerPolicy)
		fixtureGo(t, in.Root, nil, false, "build", "-o", "ignored/app", "./a")
		changeA(t, in)
		requireBinaryFailure(t, in)
	})
	t.Run("miss", func(t *testing.T) {
		var calls []string
		for i, policy := range []string{"verification: {test_timeout: 3m}\n", consumerPolicy} {
			in := binaryFixture(t, policy)
			writeFile(t, filepath.Join(in.Root, "c/c.go"), "package c\n// only C\n")
			g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
				calls = append(calls, fmt.Sprint(s.Binary, s.Args, s.Timeout))
				return runChecked(ctx, s)
			}}
			ev, err := g.Evaluate(t.Context(), in)
			if err != nil || !ev.CheckSucceeded || len(calls) != i+1 || calls[i] != calls[0] || !strings.Contains(calls[i], " ./c]") {
				t.Fatal(err, ev, calls)
			}
			if i == 1 && !strings.Contains(string(ev.Evidence), "path_not_matched") {
				t.Fatalf("missing skip: %s", ev.Evidence)
			}
		}
	})
}

func TestBinaryConsumerSavedOverlay(t *testing.T) {
	in := binaryFixture(t, consumerPolicy)
	dir := t.TempDir()
	old, overlay := filepath.Join(dir, "old.go"), filepath.Join(dir, "replace.json")
	writeFile(t, old, fixtureProgram)
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(in.Root, "a/main.go"): old}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, overlay, string(data))
	env := declaredCommandEnvironment(in.Root)
	file := strings.TrimSpace(fixtureGo(t, in.Root, env, false, "env", "GOENV"))
	if !strings.HasPrefix(file, os.Getenv("HOME")+"/") {
		t.Fatal(file)
	}
	flags := "-overlay=" + overlay
	writeFile(t, file, "GOFLAGS="+flags+"\n")
	if strings.TrimSpace(fixtureGo(t, in.Root, env, false, "env", "GOFLAGS")) != flags {
		t.Fatal("saved flags inactive")
	}
	changeA(t, in)
	fixtureGo(t, in.Root, env, false, "build", "-o", "ignored/app", "./a")
	fixtureGo(t, in.Root, env, false, "test", "-count=1", "./b")
	got, _ := os.ReadFile(filepath.Join(in.Root, "ignored/seen"))
	if string(got) != "oldold" {
		t.Fatal(string(got))
	}
	t.Log("unsafe allowlist masked both builds")
	t.Setenv("WEFT_CAPSTONE_BINARY", "stale")
	t.Setenv("WEFT_E2E_HOST_MANIFEST", "stale")
	requireBinaryFailure(t, in)
	if got, _ := os.ReadFile(file); string(got) != "GOFLAGS="+flags+"\n" {
		t.Fatal("changed user config")
	}
}
