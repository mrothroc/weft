//go:build darwin || linux

package cli_singleshot

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/procidentity"
)

const (
	proofModel   = "fixture-model"
	proofAlt     = "decoy-model"
	proofTimeout = 3 * time.Second
)

const foregroundEngine = `#!/bin/sh
set -eu
/bin/cat > "$SS_EVIDENCE/prompt"
printf '%s\n' "${0##*/}" > "$SS_EVIDENCE/engine"
printf '%s\n' "$PWD" > "$SS_EVIDENCE/roots"
printf '%s\n' "$*" > "$SS_EVIDENCE/args"
git rev-parse HEAD > "$SS_EVIDENCE/base"
case "${SS_PROOF_ACTION:-complete}" in
  exit)
    printf '42\n' > "$SS_EVIDENCE/exit"
    printf 'fixture-exit-42\n' >&2
    exit 42
    ;;
  wait)
    printf '%s\n' "$$" > "$SS_EVIDENCE/leader"
    IFS= read -r action < "$SS_EVIDENCE/release"
    if [ "$action" = crash ]; then
      printf 'SIGKILL\n' > "$SS_EVIDENCE/crash"
      printf 'fixture-sigkill\n' >&2
      kill -KILL "$$"
    fi
    [ "$action" = complete ]
    ;;
esac
printf 'fixture stage\n' >> result.txt
git add -- result.txt
git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
`

func newForegroundProof(t *testing.T) *singleShotFixture {
	t.Helper()
	f := newSingleShotFixture(t, false)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git, filepath.Join(f.bin, "git")); err != nil {
		t.Fatal(err)
	}
	f.env = singleShotEnv(f.env, "PATH="+f.bin, "WEFT_ADHOC_AUTHORITY_ROOT="+singleShotPrivateDir(t, "authority"))
	body := foregroundEngine + executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))
	for _, name := range []string{"pi", "decoy"} {
		executortest.WriteFakeExecutable(t, filepath.Join(f.bin, name), body)
	}
	return f
}

func promptProofConfig(t *testing.T, f *singleShotFixture, root string, timeout time.Duration) {
	t.Helper()
	body := fmt.Sprintf(`execution_timeout: %s
default_executor: decoy
executors:
 - {name: pi, adapter: pi, model: configured-default, binary_path: %q, max_concurrent: 1, env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, SS_EVIDENCE, SS_PROOF_ACTION]}
 - {name: decoy, adapter: pi, model: configured-default, binary_path: %q, max_concurrent: 1, env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, SS_EVIDENCE, SS_PROOF_ACTION]}
`, timeout, filepath.Join(f.bin, "pi"), filepath.Join(f.bin, "decoy"))
	singleShotWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), body, 0600)
}

func promptProofArgs(engine, root, model string) []string {
	return []string{"tasks", "dispatch", "--placement", "adhoc", "--prompt", "fixture investigation",
		"--executor", engine, "--model", model, "--root", root}
}

func proofRead(t *testing.T, f *singleShotFixture, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.evidence, name))
	if err != nil {
		t.Fatalf("%s witness: %v", name, err)
	}
	return strings.TrimSpace(string(data))
}

type proofSelection struct {
	engine string
	base   string
	model  string
}

func proofObservedSelection(t *testing.T, f *singleShotFixture) proofSelection {
	t.Helper()
	args := strings.Fields(proofRead(t, f, "args"))
	for i, arg := range args {
		if arg == "--model" && i+1 < len(args) {
			return proofSelection{proofRead(t, f, "engine"), proofRead(t, f, "base"), args[i+1]}
		}
	}
	t.Fatalf("fixture received no exact --model argument: %v", args)
	return proofSelection{}
}

func selectionRejection(actual, expected proofSelection) string {
	switch {
	case actual.engine != expected.engine:
		return "wrong_engine"
	case actual.base != expected.base:
		return "wrong_root"
	case actual.model != expected.model:
		return "wrong_model"
	default:
		return ""
	}
}

func TestCLISingleShotPromptSelectionProof(t *testing.T) {
	for _, arm := range []string{"wrong_engine", "wrong_root", "wrong_model"} {
		t.Run(arm, func(t *testing.T) {
			f := newForegroundProof(t)
			base := singleShotGit(t, f.root, "rev-parse", "HEAD")
			promptProofConfig(t, f, f.root, 30*time.Second)
			// Private clones have lease-specific common directories. Distinguish
			// the two sources by the pinned HEAD seen before the engine writes.
			intendedRoot := f.root
			expected := proofSelection{"pi", base, proofModel}
			altered := expected
			commandRoot := f.root
			switch arm {
			case "wrong_engine":
				altered.engine = "decoy"
			case "wrong_root":
				decoy := newSingleShotFixture(t, false)
				singleShotWrite(t, filepath.Join(decoy.root, "result.txt"), "decoy base\n", 0600)
				singleShotGit(t, decoy.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
					"commit", "-qam", "decoy base")
				altered.base = singleShotGit(t, decoy.root, "rev-parse", "HEAD")
				if altered.base == base {
					t.Fatal("decoy root has the expected root's base")
				}
				f.root, commandRoot = decoy.root, decoy.root
				promptProofConfig(t, f, commandRoot, 30*time.Second)
			case "wrong_model":
				altered.model = proofAlt
			}

			out, stderr, code := f.run(t, promptProofArgs(altered.engine, commandRoot, altered.model)...)
			t.Logf("altered exit=%d\n%s\n%s", code, out, stderr)
			if code != 0 {
				t.Fatalf("altered dispatch exited %d before the selection oracle", code)
			}
			actual := proofObservedSelection(t, f)
			t.Logf("altered selection=%+v", actual)
			if actual != altered || selectionRejection(actual, expected) != arm {
				t.Fatalf("%s mutation did not apply and reach the selection oracle: got %+v want %+v", arm, actual, altered)
			}
			singleShotTerminal(t, out, 0, "completed")

			// Keep the same cwd on the wrong-root arm, so the restored run
			// exercises the explicit --root even with a competing repository.
			if err := os.Remove(filepath.Join(f.evidence, "roots")); err != nil {
				t.Fatal(err)
			}
			out, stderr, code = f.run(t, promptProofArgs(expected.engine, intendedRoot, expected.model)...)
			t.Logf("restored exit=%d\n%s\n%s", code, out, stderr)
			if code != 0 {
				t.Fatalf("restored dispatch exited %d before the selection oracle", code)
			}
			actual = proofObservedSelection(t, f)
			t.Logf("restored selection=%+v", actual)
			if selectionRejection(actual, expected) != "" {
				t.Fatalf("%s restored selection: got %+v want %+v", arm, actual, expected)
			}
			f.root = intendedRoot
			f.assertResult(t, out, base, 1)
		})
	}
}

func TestCLISingleShotPromptStartAndExitProof(t *testing.T) {
	for _, arm := range []string{"failed_start", "nonzero_exit"} {
		t.Run(arm, func(t *testing.T) {
			f := newForegroundProof(t)
			base := singleShotGit(t, f.root, "rev-parse", "HEAD")
			promptProofConfig(t, f, f.root, 30*time.Second)
			args := promptProofArgs("pi", f.root, proofModel)
			engine := filepath.Join(f.bin, "pi")
			original, err := os.ReadFile(engine)
			if err != nil {
				t.Fatal(err)
			}
			if arm == "failed_start" {
				interpreter := filepath.Join(f.bin, "missing-interpreter")
				mutant := "#!" + interpreter + "\n"
				singleShotWrite(t, engine, mutant, 0700)
				info, err := os.Stat(engine)
				raw, readErr := os.ReadFile(engine)
				_, interpreterErr := os.Stat(interpreter)
				if err != nil || info.Mode().Perm()&0111 == 0 || readErr != nil || string(raw) != mutant ||
					!errors.Is(interpreterErr, os.ErrNotExist) {
					t.Fatal("failed-start mutation did not install an executable with a missing interpreter")
				}
				t.Log("altered engine has execute bits and a missing shebang interpreter")
			} else {
				f.env = singleShotEnv(f.env, "SS_PROOF_ACTION=exit")
			}
			out, stderr, code := f.run(t, args...)
			t.Logf("altered exit=%d\n%s\n%s", code, out, stderr)
			// A launch that never starts a child is a host problem, not an engine
			// verdict: dispatch reports infrastructure_error (exit 2). An engine
			// that runs and exits nonzero is a recorded engine failure (exit 5).
			wantCode, wantOutcome := 5, "failed"
			if arm == "failed_start" {
				wantCode, wantOutcome = 2, "infrastructure_error"
			}
			if code != wantCode || strings.Contains(out, "result=validated") {
				t.Fatalf("%s CLI did not reject the altered run", arm)
			}
			singleShotTerminal(t, out, wantCode, wantOutcome)
			if arm == "failed_start" {
				if _, err := os.Stat(filepath.Join(f.evidence, "engine")); !errors.Is(err, os.ErrNotExist) ||
					!strings.Contains(out, "START_EXECUTABLE_NOT_FOUND") {
					t.Fatalf("failed-start witness or diagnostic missing: %v", err)
				}
				singleShotWrite(t, engine, string(original), 0700)
				if got, err := os.ReadFile(engine); err != nil || string(got) != string(original) {
					t.Fatalf("engine was not restored byte for byte: %v", err)
				}
			} else {
				if proofRead(t, f, "exit") != "42" || !strings.Contains(out, "fixture-exit-42") {
					t.Fatal("nonzero-exit witness or diagnostic missing")
				}
				t.Log("altered engine reached exit 42")
				f.env = singleShotEnv(f.env, "SS_PROOF_ACTION=complete")
				if err := os.Remove(filepath.Join(f.evidence, "roots")); err != nil {
					t.Fatal(err)
				}
			}
			out, stderr, code = f.run(t, args...)
			t.Logf("restored exit=%d\n%s\n%s", code, out, stderr)
			if code != 0 {
				t.Fatal("restored dispatch failed")
			}
			assertForegroundResult(t, f, out, base)
		})
	}
}

// A previous failed attempt may have retained a separate branch. Validate the
// exact restored result reference using the source repository.
func assertForegroundResult(t *testing.T, f *singleShotFixture, output, base string) {
	t.Helper()
	singleShotTerminal(t, output, 0, "completed")
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.HasPrefix(line, "result=validated ") {
			continue
		}
		var repo, ref, observedBase, head string
		if _, err := fmt.Sscanf(line, "result=validated repository=%q ref=%q base=%q head=%q",
			&repo, &ref, &observedBase, &head); err != nil {
			t.Fatal(err)
		}
		if repo != filepath.Join(f.root, ".git") || observedBase != base || head == base ||
			singleShotGit(t, f.root, "rev-parse", "HEAD") != base ||
			singleShotGit(t, f.root, "rev-parse", "--verify", ref) != head ||
			singleShotGit(t, f.root, "show", head+":result.txt") != "base\nfixture stage" {
			t.Fatalf("restored result does not match source or requested change: %s", line)
		}
		return
	}
	t.Fatal("restored dispatch produced no validated result")
}

func TestCLISingleShotPromptProcessProof(t *testing.T) {
	for _, arm := range []string{"timeout", "crash", "interrupt"} {
		t.Run(arm, func(t *testing.T) {
			for _, altered := range []bool{true, false} {
				name := "restored"
				if altered {
					name = "altered"
				}
				t.Run(name, func(t *testing.T) { runForegroundProcessProof(t, arm, altered) })
			}
		})
	}
}

func runForegroundProcessProof(t *testing.T, arm string, altered bool) {
	t.Helper()
	f := newForegroundProof(t)
	base := singleShotGit(t, f.root, "rev-parse", "HEAD")
	timeout := 30 * time.Second
	if altered && arm == "timeout" {
		timeout = proofTimeout
	}
	promptProofConfig(t, f, f.root, timeout)
	f.env = singleShotEnv(f.env, "SS_PROOF_ACTION=wait")
	fifo := filepath.Join(f.evidence, "release")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}

	cmd := f.command(t, promptProofArgs("pi", f.root, proofModel)...)
	outPath := filepath.Join(f.evidence, "output")
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	failProcess := func(problem error) {
		raw, readErr := os.ReadFile(outPath)
		select {
		case <-done:
			t.Fatalf("%v (CLI exit=%d, wait=%v, output read=%v)\n%s",
				problem, cmd.ProcessState.ExitCode(), waitErr, readErr, raw)
		default:
			t.Fatalf("%v (CLI still running, output read=%v)\n%s", problem, readErr, raw)
		}
	}
	probe := procidentity.ExecutionProbe{}
	var identity execproc.ProcessIdentity
	defer func() {
		select {
		case <-done:
		default:
			if identity.PID != 0 {
				// Give a known engine a normal release before the CLI join.
				_ = writeProofRelease(fifo, "complete")
			}
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
	}()

	leader, err := singleShotWaitWitness(t.Context(), filepath.Join(f.evidence, "leader"), done)
	if err != nil {
		failProcess(err)
	}
	pid, err := strconv.Atoi(leader)
	if err != nil {
		t.Fatal(err)
	}
	identity, err = probe.Capture(t.Context(), pid)
	if err != nil || identity.ParentPID != cmd.Process.Pid || identity.Group != pid ||
		identity.Birth == "" || identity.Zombie {
		failProcess(fmt.Errorf("live engine identity witness: %+v: %v", identity, err))
	}
	t.Logf("engine reached barrier: pid=%d group=%d timeout=%s", identity.PID, identity.Group, timeout)
	action, outcome, exit := "complete", "completed", 0
	switch {
	case altered && arm == "timeout":
		action, outcome, exit = "", "execution_timeout", 5
	case altered && arm == "crash":
		action, outcome, exit = "crash", "failed", 5
	case altered && arm == "interrupt":
		action, outcome, exit = "", "interrupted", 130
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			failProcess(err)
		}
		t.Logf("sent SIGINT to foreground CLI pid=%d while fixture engine was live", cmd.Process.Pid)
	case arm == "timeout":
		select {
		case <-done:
			failProcess(errors.New("restored timeout did not outlast the altered timeout"))
		case <-time.After(proofTimeout):
		}
	}
	if action != "" {
		if err := releaseProofEngine(fifo, action, done); err != nil {
			failProcess(err)
		}
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		failProcess(errors.New("foreground CLI did not settle"))
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("exit=%d\n%s", cmd.ProcessState.ExitCode(), raw)
	if cmd.ProcessState.ExitCode() != exit {
		t.Fatalf("%s exit=%d want %d", arm, cmd.ProcessState.ExitCode(), exit)
	}
	singleShotTerminal(t, string(raw), exit, outcome)
	if live := singleShotLive(t, []execproc.ProcessIdentity{identity}); len(live) != 0 {
		t.Fatalf("engine still live after CLI returned: %+v", live)
	}
	if !altered {
		f.assertResult(t, string(raw), base, 1)
		return
	}
	if strings.Contains(string(raw), "result=validated") {
		t.Fatal("altered execution claimed a successful result")
	}
	if arm == "crash" && (proofRead(t, f, "crash") != "SIGKILL" || !strings.Contains(string(raw), "fixture-sigkill")) {
		t.Fatal("engine did not reach the SIGKILL mutation")
	}
}

func releaseProofEngine(fifo, action string, done <-chan struct{}) error {
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		err := writeProofRelease(fifo, action)
		if !errors.Is(err, unix.ENXIO) {
			return err
		}
		select {
		case <-done:
			return errors.New("foreground CLI exited before releasing its engine")
		case <-deadline.C:
			return errors.New("engine never opened its release barrier")
		case <-poll.C:
		}
	}
}

func writeProofRelease(fifo, action string) error {
	file, err := os.OpenFile(fifo, os.O_WRONLY|unix.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	_, err = fmt.Fprintln(file, action)
	return err
}
