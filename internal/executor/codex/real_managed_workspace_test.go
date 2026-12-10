package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

// This probe requires explicit opt-in and temporary authentication provisioned
// by the operator. It never reads or copies the operator's credential files.
func TestRealCodexManagedWorkspaceCommit(t *testing.T) {
	if os.Getenv("WEFT_CODEX_MANAGED_PROBE") != "1" {
		t.Skip("set WEFT_CODEX_MANAGED_PROBE=1 to run the real engine probe")
	}
	model := os.Getenv("WEFT_CODEX_PROBE_MODEL")
	if model == "" {
		t.Fatal("set WEFT_CODEX_PROBE_MODEL to the exact installed engine model")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := realCodexProbeHome(t)
	versionCtx, versionCancel := context.WithTimeout(t.Context(), 10*time.Second)
	version, err := exec.CommandContext(versionCtx, binary, "--version").CombinedOutput()
	versionCancel()
	if err != nil {
		t.Fatalf("real engine version probe failed: %v: %s", err, version)
	}
	t.Logf("real binary=%s version=%s", binary, strings.TrimSpace(string(version)))
	root, err := os.MkdirTemp(home, "managed-probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	f := managedCodexRepo(t, root)
	sourceHead := codexGit(t, f.repo, "rev-parse", "HEAD")
	shim, record := realCodexArgvRecorder(t, root, binary)
	cfg := executor.ExecutorConfig{Name: "codex", Model: model, Sandbox: "workspace-write", ExecutionTimeout: 2 * time.Minute, Invocation: &executor.InvocationSettings{Session: &executor.NativeSessionRequest{Principal: "fixture-author", PortabilityScope: "fixture"}}}
	wantDirty := os.Getenv("WEFT_CODEX_PROBE_EXPECT_UNCOMMITTED") == "1"
	for _, turn := range []string{"fresh", "resume"} {
		before := codexGit(t, f.ws.RootDir, "rev-parse", "HEAD")
		if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		adapter, err := NewAdapterFactory(func(string) (string, error) { return shim, nil })(cfg)
		if err != nil {
			t.Fatal(err)
		}
		quest := testQuest()
		quest.Task.Description = fmt.Sprintf("In this throwaway workspace, execute one normal sandboxed shell command that first writes exactly 'after-%s\\n' into line.txt, then runs git add -- line.txt and git commit -m 'managed fixture %s'. Make the edit before attempting Git. You must make your own commit. Never request escalation, change sandbox settings, or use another directory. If Git is refused, leave the one-line edit in place and report the refusal.", turn, turn)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		session, runErr := invokeManagedCodex(ctx, f, adapter, quest)
		timedOut := ctx.Err()
		cancel()
		args := recordedCodexArgs(t, record)
		t.Logf("%s actual argv=%q", turn, args)
		status := codexGit(t, f.ws.RootDir, "status", "--porcelain", "--untracked-files=all")
		head := codexGit(t, f.ws.RootDir, "rev-parse", "HEAD")
		content, err := os.ReadFile(filepath.Join(f.ws.RootDir, "line.txt"))
		if err != nil {
			t.Fatal(err)
		}
		ref, captureErr := coreexecutor.CaptureWorkspaceResult(t.Context(), f.ws, f.ws.ManagedIdentity.Lease)
		t.Logf("%s engine_error=%v timeout=%v status=%q head=%s capture=%+v capture_error=%v", turn, runErr, timedOut, status, head, ref, captureErr)
		if timedOut != nil {
			t.Fatalf("real engine %s exceeded its two-minute deadline; check transport/rate limits and rerun: %v", turn, runErr)
		}
		if string(content) != "after-"+turn+"\n" {
			t.Fatalf("real engine did not make the required edit; authentication, rate limit or sandbox startup failure is inconclusive (engine error: %v)", runErr)
		}
		if codexGit(t, f.repo, "rev-parse", "HEAD") != sourceHead || codexGit(t, f.repo, "status", "--porcelain", "--untracked-files=all") != "" {
			t.Fatal("source checkout changed")
		}
		if wantDirty {
			for _, arg := range args {
				if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
					t.Fatal("mutation did not remove the adapter's writable-root override")
				}
			}
			if turn != "fresh" || head != before || status == "" || captureErr == nil || !strings.Contains(captureErr.Error(), "managed result has uncommitted tracked or untracked changes") {
				t.Fatalf("drop-grant control did not produce the required dirty-result refusal: %v", captureErr)
			}
			t.Log("mutation control observed the required uncommitted-changes refusal")
			return
		}
		assertRealCodexGrant(t, args, expectedManagedRoots(t, f))
		if runErr != nil || session == nil || head == before || status != "" || captureErr != nil || ref == nil || ref.HeadCommit != head {
			t.Fatalf("real engine %s did not deliver its own clean commit; rate limits/timeouts are retryable probe failures, not success: %v / %v", turn, runErr, captureErr)
		}
		t.Logf("%s committed result: %s\n%s", turn, ref.HeadCommit, codexGit(t, f.ws.RootDir, "show", "--format=oneline", "--stat", "HEAD"))
		cfg.Invocation.Session.Resume = session
	}
}

func realCodexProbeHome(t *testing.T) string {
	t.Helper()
	home := os.Getenv("WEFT_CODEX_PROBE_HOME")
	if home == "" {
		home = t.TempDir()
	}
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Clean(home)
	if !filepath.IsAbs(home) {
		t.Fatal("WEFT_CODEX_PROBE_HOME must be absolute")
	}
	allowed := false
	for _, parent := range []string{os.TempDir(), "/tmp"} {
		physical, err := filepath.EvalSymlinks(parent)
		if err == nil && home != physical && pathContains(physical, home) {
			allowed = true
		}
	}
	if !allowed {
		t.Fatal("WEFT_CODEX_PROBE_HOME must be a private directory below a system temporary directory")
	}
	// Bound every policy operation to this validated temporary home, even if a
	// path component is replaced by a symlink after validation.
	probeHome, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := probeHome.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	codexHome := filepath.Join(home, ".codex")
	if err := probeHome.Mkdir(".codex", 0700); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	stat, err := probeHome.Lstat(".codex")
	if err != nil || !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("temporary CODEX_HOME must be a real directory: %v", err)
	}
	t.Setenv("CODEX_HOME", codexHome)
	// Refuse an existing config rather than silently changing supplied policy.
	config, err := probeHome.OpenFile(".codex/config.toml", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatalf("temporary engine home must have authentication only, without config.toml: %v", err)
	}
	t.Cleanup(func() {
		if err := probeHome.Remove(".codex/config.toml"); err != nil {
			t.Error(err)
		}
	})
	_, writeErr := config.WriteString("approval_policy = \"never\"\nsandbox_mode = \"workspace-write\"\n[sandbox_workspace_write]\nexclude_slash_tmp = true\nexclude_tmpdir_env_var = true\n")
	closeErr := config.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write temporary policy: %v / %v", writeErr, closeErr)
	}
	return home
}

func TestRealCodexProbeHomePolicy(t *testing.T) {
	home := t.TempDir()
	engineHome := filepath.Join(home, ".codex")
	if err := os.Mkdir(engineHome, 0700); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(engineHome, "fixture-auth")
	if err := os.WriteFile(auth, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(engineHome, "config.toml")
	t.Run("temporary-policy", func(t *testing.T) {
		t.Setenv("WEFT_CODEX_PROBE_HOME", home)
		physical, err := filepath.EvalSymlinks(home)
		if err != nil {
			t.Fatal(err)
		}
		if got := realCodexProbeHome(t); got != physical {
			t.Fatalf("probe home = %q, want %q", got, physical)
		}
		data, err := os.ReadFile(policy)
		if err != nil || !strings.Contains(string(data), `approval_policy = "never"`) || !strings.Contains(string(data), `exclude_slash_tmp = true`) {
			t.Fatalf("temporary sandbox policy missing: %s / %v", data, err)
		}
	})
	if _, err := os.Stat(policy); !os.IsNotExist(err) {
		t.Fatalf("policy not removed during cleanup: %v", err)
	}
	if data, err := os.ReadFile(auth); err != nil || string(data) != "fixture" {
		t.Fatalf("probe changed existing authentication fixture: %q / %v", data, err)
	}
}

func realCodexArgvRecorder(t *testing.T, root, binary string) (string, string) {
	t.Helper()
	record := filepath.Join(root, "actual-argv")
	shim := filepath.Join(root, "codex-recorder")
	quotedBinary := "'" + strings.ReplaceAll(binary, "'", "'\\''") + "'"
	script := "#!/bin/sh\nset -eu\nif [ \"$1\" = --version ]; then exec " + quotedBinary + " --version; fi\nprintf '%s\\n' \"$@\" > \"${0%/*}/actual-argv\"\nexec " + quotedBinary + " \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return shim, record
}

func assertRealCodexGrant(t *testing.T, args, roots []string) {
	t.Helper()
	want, err := json.Marshal(roots)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, arg := range args {
		if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
			count++
			if arg != "sandbox_workspace_write.writable_roots="+string(want) {
				t.Fatalf("unexpected real engine roots: %s", arg)
			}
		}
	}
	if count != 1 {
		t.Fatalf("real adapter supplied %d root overrides, want exactly one", count)
	}
}
