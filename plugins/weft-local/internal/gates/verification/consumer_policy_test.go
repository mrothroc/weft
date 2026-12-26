package verification

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBinaryConsumerPolicy(t *testing.T) {
	in := binaryFixture(t, consumerPolicy)
	file := filepath.Join(in.Root, ".weft/process.yaml")
	for _, pair := range [][2]string{
		{"rules:", "typo:"},
		{"build:", "build: []\n    build:"},
		{"[a/, daemon/]", "[]"},
		{"a/", "../"},
		{"./b", "./..."},
		{"2s", "4m"},
		{"2s", "0s"},
		{"'^TestBinary$'", "' '"},
		{"'^TestBinary$'", "'A/(a|)'"},
		{"'^TestBinary$'", "'A//b'"},
		{"test_timeout: 3m", "commands: []"},
		{"test_timeout: 3m", "test_timeout: 3m\n  go_test: [go, test]\n  environment: {required: [HOME]}"},
		{"rules:", "launcher: []\n    rules:"},
		{"package:", "badkey: value\n        package:"},
		{"[a/, daemon/]", "[a/, a/]"},
		{"test_timeout: 3m", ""},
	} {
		writeFile(t, file, commandPolicyWorkflow+strings.Replace(consumerPolicy, pair[0], pair[1], 1))
		if ValidateProjectBudget(in.Root, 75*time.Minute) == nil {
			t.Errorf("accepted %v", pair)
		}
	}
	writeFile(t, file, commandPolicyWorkflow)
	if _, err := LoadBoundPolicy(t.Context(), in.Root, in.BaseCommit); err == nil {
		t.Error("hidden committed consumers")
	}
	writeFile(t, file, commandPolicyWorkflow+consumerPolicy)
	if err := ValidateProjectBudget(in.Root, 75*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := compileStandalonePolicy("standalone", []byte(consumerPolicy)); err == nil {
		t.Fatal("accepted standalone")
	}
}

func TestBinaryConsumerBuildFailure(t *testing.T) {
	for _, build := range []string{"'false'", "missing-tool-fixture", "sh, -c, 'echo permission denied >&2 && exit 1'"} {
		in := binaryFixture(t, strings.Replace(consumerPolicy, "go, build, -o, ignored/app, ./a", build, 1))
		fixtureGo(t, in.Root, nil, false, "build", "-o", "ignored/app", "./a")
		changeA(t, in)
		ev, err := new(BuildTestGate).Evaluate(t.Context(), in)
		if err != nil || !ev.Blocked || len(ev.Findings) == 0 || ev.Findings[0].Category != "consumer_build_failed" || !strings.Contains(ev.BlockReason(), "./b") {
			t.Errorf("build %q: %+v %v", build, ev, err)
		}
		if _, err := os.Stat(filepath.Join(in.Root, "ignored/seen")); !os.IsNotExist(err) {
			t.Fatal("stale binary executed")
		}
	}
}

func TestBinaryConsumerSelection(t *testing.T) {
	for _, name := range []string{"a/file", "daemon/file", "daemonx/file", "move", "unknown"} {
		t.Run(name, func(t *testing.T) {
			in := binaryFixture(t, consumerPolicy)
			switch name {
			case "move":
				writeFile(t, filepath.Join(in.Root, "a/other.go"), fixtureProgram)
				selectionGit(t, in.Root, "mv", "a/main.go", "moved.go")
			case "unknown":
				in.BaseCommit = ""
			default:
				writeFile(t, filepath.Join(in.Root, name), "input")
			}
			ev, err := new(BuildTestGate).Evaluate(t.Context(), in)
			want := "ran"
			if name == "daemonx/file" {
				want = "path_not_matched"
			}
			if name == "unknown" {
				want = "paths_unknown"
			}
			if err != nil || !ev.CheckSucceeded || !strings.Contains(string(ev.Evidence), want) {
				t.Fatalf("%+v %v %s", ev, err, ev.Evidence)
			}
		})
	}
}
