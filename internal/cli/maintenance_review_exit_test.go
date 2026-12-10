package cli

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/spf13/cobra"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0ReviewCLIProcess(t *testing.T) {
	if os.Getenv("GO_M0_REVIEW_CHILD") != "1" {
		return
	}
	skipAppInit["review-fail"] = true
	rootCmd.AddCommand(&cobra.Command{Use: "review-fail", RunE: func(*cobra.Command, []string) error {
		if os.Getenv("GO_M0_REVIEW_FORCE") == "1" {
			_, _ = os.Stdout.WriteString("forced exit reached\n")
			if os.Getenv("GO_M0_REVIEW_BLOCK_LOG") == "1" {
				slog.SetDefault(slog.New(blockedExitHandler{}))
			}
			exitCLIProcess(1, true)
		}
		return errors.New("review command refused")
	}})
	os.Args = []string{os.Args[0], "review-fail"}
	if os.Getenv("GO_M0_REVIEW_GATE") == "1" {
		os.Args = []string{os.Args[0], "gate", "run", "sample", "--evidence", "{}"}
	}
	Execute()
	t.Fatal("failed command returned")
}

func reviewCLIChild(t *testing.T, root, runtime string) *exec.Cmd {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), binary, "-test.run=^TestM0ReviewCLIProcess$")
	child.Dir = root
	child.Env = append(os.Environ(), "GO_M0_REVIEW_CHILD=1", runtimepath.Env+"="+runtime)
	return child
}

func TestM0RuntimePreflightLeavesNoEnrollment(t *testing.T) {
	for _, shape := range []string{"permissions", "symlink", "relative", "file", "inside-checkout"} {
		t.Run(shape, func(t *testing.T) {
			root := t.TempDir()
			runtime := runtimeenv.NewRuntimeRoot(t)
			switch shape {
			case "permissions":
				if err := os.Chmod(runtime, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(runtime, alias); err != nil {
					t.Fatal(err)
				}
				runtime = alias
			case "relative":
				runtime = "relative-runtime"
			case "file":
				runtime = filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(runtime, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "inside-checkout":
				cliartifact.InitGitRepoForCLI(t, root)
				runtime = filepath.Join(root, "runtime")
				if err := runtimepath.EnsurePrivateDirectory(runtime); err != nil {
					t.Fatal(err)
				}
			}
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			legacy, err := runtimepath.Resolve("", home)
			if err != nil {
				t.Fatal(err)
			}
			sharedJournal := filepath.Join(legacy.Root, "maintenance")
			before := maintenanceJournalEvidence(t, sharedJournal)
			child := reviewCLIChild(t, root, runtime)
			output, err := child.CombinedOutput()
			if err == nil || strings.Contains(string(output), "review command refused") {
				t.Fatalf("runtime preflight did not refuse first: %v %s", err, output)
			}
			if after := maintenanceJournalEvidence(t, sharedJournal); after != before {
				t.Fatalf("refused runtime changed shared maintenance state: before=%s after=%s", before, after)
			}
			candidates := []string{filepath.Join(root, "relative-runtime", "maintenance")}
			if shape != "relative" && shape != "file" {
				candidates = append(candidates, filepath.Join(runtime, "maintenance"))
			}
			for _, path := range candidates {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused runtime left maintenance state at %q: %v", path, err)
				}
			}
		})
	}
}

func TestM0CommandErrorFinishesCohorts(t *testing.T) {
	for _, mode := range []string{"ordinary", "gate"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			runtime := runtimeenv.NewRuntimeRoot(t)
			child := reviewCLIChild(t, root, runtime)
			if mode == "gate" {
				child.Env = append(child.Env, "GO_M0_REVIEW_GATE=1")
			}
			output, err := child.CombinedOutput()
			if err == nil {
				t.Fatalf("command unexpectedly succeeded: %s", output)
			}
			if mode == "ordinary" && !strings.Contains(string(output), "review command refused") {
				t.Fatalf("wrong command failure: %s", output)
			}
			if mode == "gate" && !strings.Contains(string(output), `"status":"error"`) {
				t.Fatalf("wrong gate failure: %s", output)
			}
			data, err := os.ReadFile(filepath.Join(runtime, "maintenance", "index.json"))
			if err != nil {
				t.Fatal(err)
			}
			var index struct {
				Cohorts map[string]struct {
					PID      int
					Finished bool
				}
			}
			if err := json.Unmarshal(data, &index); err != nil {
				t.Fatal(err)
			}
			for id, record := range index.Cohorts {
				if record.PID == child.ProcessState.Pid() && !record.Finished {
					t.Fatalf("failed command left live cohort %s: %s", id, data)
				}
			}
		})
	}
}

func TestM0EmergencyExitKeepsUnprovenCohorts(t *testing.T) {
	root := t.TempDir()
	runtime := runtimeenv.NewRuntimeRoot(t)
	child := reviewCLIChild(t, root, runtime)
	child.Env = append(child.Env, "GO_M0_REVIEW_FORCE=1")
	output, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "forced exit reached") {
		t.Fatalf("wrong emergency exit: %v %s", err, output)
	}
	data, err := os.ReadFile(filepath.Join(runtime, "maintenance", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Cohorts map[string]struct {
			PID               int
			Closing, Finished bool
		}
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range index.Cohorts {
		if record.PID != child.ProcessState.Pid() {
			continue
		}
		found = true
		if record.Finished {
			t.Fatalf("emergency exit falsely certified drain: %s", data)
		}
	}
	if !found {
		t.Fatal("emergency exit discarded unproven cohorts")
	}
}

type blockedExitHandler struct{}

func (blockedExitHandler) Enabled(context.Context, slog.Level) bool   { return true }
func (blockedExitHandler) Handle(context.Context, slog.Record) error  { select {} }
func (handler blockedExitHandler) WithAttrs([]slog.Attr) slog.Handler { return handler }
func (handler blockedExitHandler) WithGroup(string) slog.Handler      { return handler }

func TestM0EmergencyExitDoesNotWaitForLogging(t *testing.T) {
	root := t.TempDir()
	runtime := runtimeenv.NewRuntimeRoot(t)
	child := reviewCLIChild(t, root, runtime)
	child.Env = append(child.Env, "GO_M0_REVIEW_FORCE=1", "GO_M0_REVIEW_BLOCK_LOG=1")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	bounded := exec.CommandContext(ctx, child.Path, child.Args[1:]...)
	bounded.Dir, bounded.Env = child.Dir, child.Env
	output, err := bounded.CombinedOutput()
	if err == nil || bounded.ProcessState == nil || bounded.ProcessState.ExitCode() != 1 {
		t.Fatalf("emergency exit blocked on logging: %v %s", err, output)
	}
}
