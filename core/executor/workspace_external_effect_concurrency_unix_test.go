//go:build unix

package executor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type effectNativeAllocation struct {
	conn        net.Conn
	done        chan error
	workspace   *Workspace
	provisioner Provisioner
	failures    string
	git         string
	joined      bool
}

func requireEffectNativeCarrier(t *testing.T) {
	t.Helper()
	if os.Getenv("EFFECT_NATIVE_REPRO") != "1" {
		t.Skip("native barrier measurement requires explicit driver admission")
	}
}

func prepareEffectNativeShim(t *testing.T, roots ...string) (string, string) {
	t.Helper()
	if os.Getenv("EFFECT_NATIVE_SHIM") == "1" {
		return os.Getenv("EFFECT_NATIVE_GIT"), os.Getenv("EFFECT_NATIVE_FAILURES")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shimDir := t.TempDir()
	files, err := os.OpenRoot(filepath.Dir(binary))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; the executable read is checked below.
	data, err := files.ReadFile(filepath.Base(binary))
	if err != nil {
		t.Fatal(err)
	}
	shimFiles, err := os.OpenRoot(shimDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shimFiles.Close() }() // Root close is cleanup; the shim write is checked below.
	if err := shimFiles.WriteFile("git", data, 0700); err != nil {
		t.Fatal(err)
	}
	roots = append(roots, shimDir)
	encoded, _ := json.Marshal(roots)
	failures := filepath.Join(t.TempDir(), "failures")
	t.Setenv("EFFECT_NATIVE_GIT", realGit)
	t.Setenv("EFFECT_NATIVE_SHIM", "1")
	t.Setenv("EFFECT_NATIVE_FAILURES", failures)
	t.Setenv("EFFECT_NATIVE_ROOTS", string(encoded))
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return realGit, failures
}

func parkEffectNativeAllocation(t *testing.T, repo, base string) *effectNativeAllocation {
	t.Helper()
	realGit, failures := prepareEffectNativeShim(t, repo, base)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Managed fixtures override TMPDIR with a long pool path. Unix control
	// sockets need a short independent fixture directory on every platform.
	dir, err := os.MkdirTemp("/tmp", "effect-native-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	_ = listener.(*net.UnixListener).SetDeadline(time.Now().Add(20 * time.Second))
	common := worktreeCharacterizationGit(t, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	hook := filepath.Join(common, "hooks", "reference-transaction")
	// This is a real native prepared-HEAD transaction barrier. The fixture
	// never creates or edits worktree administrative state itself.
	body := "#!/bin/sh\nEFFECT_NATIVE_HOOK=1 exec '" + strings.ReplaceAll(binary, "'", "'\"'\"'") + "' \"$@\"\n"
	hookFiles, err := os.OpenRoot(filepath.Dir(hook))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hookFiles.Close() }() // Root close is cleanup; the hook write is checked below.
	if err := hookFiles.WriteFile(filepath.Base(hook), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(hook) })
	var roots []string
	_ = json.Unmarshal([]byte(os.Getenv("EFFECT_NATIVE_ROOTS")), &roots)
	encoded, _ := json.Marshal(append(roots, repo, base, common, dir))
	t.Setenv("EFFECT_NATIVE_SOCKET", listener.Addr().String())
	t.Setenv("EFFECT_NATIVE_ONCE", filepath.Join(dir, "once"))
	t.Setenv("EFFECT_NATIVE_ROOTS", string(encoded))
	lease := &ManagedWorktreeLease{Ref: LeaseRef{Token: "native-allocation-token", Generation: "native-allocation-generation"}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, SourceRoot: repo, Lease: lease})
	if err != nil {
		t.Fatal(err)
	}
	allocation := &effectNativeAllocation{done: make(chan error, 1), provisioner: p, failures: failures, git: realGit}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	go func() {
		allocation.workspace, err = p.Provision(ctx, ProvisionOpts{RepoURL: repo, RunID: "native-run", TaskID: "native-allocation", Lease: lease.Ref})
		allocation.done <- err
	}()
	t.Cleanup(func() {
		if allocation.conn != nil {
			_, _ = fmt.Fprintln(allocation.conn, "release")
			_ = allocation.conn.Close()
			allocation.conn = nil
		}
		if !allocation.joined {
			select {
			case <-allocation.done:
				allocation.joined = true
			case <-time.After(5 * time.Second):
				cancel()
				t.Error("native allocation cleanup did not join")
			}
		}
	})
	accepted := make(chan net.Conn, 1)
	go func() { conn, _ := listener.Accept(); accepted <- conn }()
	select {
	case conn := <-accepted:
		if conn == nil {
			t.Fatal("NATIVE_BARRIER_UNAVAILABLE: prepared HEAD transaction was not observed")
		}
		allocation.conn = conn
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || line != "prepared HEAD\n" {
			t.Fatalf("native barrier receipt: %q %v", line, err)
		}
	case err := <-allocation.done:
		allocation.joined = true
		t.Fatalf("NATIVE_BARRIER_UNAVAILABLE: allocation completed without prepared HEAD receipt: %v", err)
	case <-ctx.Done():
		t.Fatal("NATIVE_BARRIER_UNAVAILABLE: allocation watchdog; no measured git cause")
	}
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		var state []string
		for _, name := range []string{"gitdir", "commondir", "HEAD", "HEAD.lock", "index", "index.lock"} {
			_, err := os.Stat(filepath.Join(common, "worktrees", entry.Name(), name))
			state = append(state, fmt.Sprintf("%s=%t", name, err == nil))
		}
		t.Log("native-admin-state", strings.Join(state, " "))
	}
	version := exec.Command(realGit, "--version")
	out, err := version.Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Log("native-build", strings.TrimSpace(string(out)), "barrier=prepared_HEAD", "shared_common="+effectDigest(common))
	return allocation
}

func (a *effectNativeAllocation) release(t *testing.T) {
	t.Helper()
	if _, err := fmt.Fprintln(a.conn, "release"); err != nil {
		t.Fatal(err)
	}
	_ = a.conn.Close()
	a.conn = nil
	if err := <-a.done; err != nil {
		a.joined = true
		t.Fatalf("settled allocation failed: %v", err)
	}
	a.joined = true
	if a.workspace == nil {
		t.Fatal("settled allocation has no workspace")
	}
	if err := a.provisioner.Cleanup(context.Background(), a.workspace); err != nil {
		t.Fatal(err)
	}
}

func (a *effectNativeAllocation) assertHeld(t *testing.T) {
	t.Helper()
	if _, err := fmt.Fprintln(a.conn, "echo"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(a.conn).ReadString('\n')
	if err != nil || line != "held HEAD\n" {
		t.Fatalf("native transaction was no longer parked after scan: %q %v", line, err)
	}
}

func (a *effectNativeAllocation) records(t *testing.T, root string) []effectNativeFailure {
	t.Helper()
	return a.scan(t, root, true)
}

// scan reads the shim's receipts; a quiet scan can be repeated while waiting.
func (a *effectNativeAllocation) scan(t *testing.T, root string, log bool) []effectNativeFailure {
	t.Helper()
	receiptFiles, err := os.OpenRoot(filepath.Dir(a.failures))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = receiptFiles.Close() }() // Root close is cleanup; the receipt read is checked below.
	data, err := receiptFiles.ReadFile(filepath.Base(a.failures))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var result []effectNativeFailure
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var record effectNativeFailure
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Root == effectNativeRootKey(root) && slices.Contains(record.Args, "--no-replace-objects") {
			encoded, _ := json.Marshal(record)
			if log {
				t.Log("NATIVE_SCAN_RECEIPT", string(encoded))
			}
			if record.ExitCode != nil && *record.ExitCode > 0 {
				result = append(result, record)
				if log {
					t.Log("MEASURED_NATIVE_GIT_CAUSE", string(encoded))
				}
			}
		}
	}
	return result
}

func nativeEffectContext(t *testing.T, roots ...string) context.Context {
	return WithDiagnosticSanitizers(t.Context(), DiagnosticSanitizers{
		Publication: func(original string) string {
			for _, root := range roots {
				original = strings.ReplaceAll(original, root, "<path>")
			}
			return original
		},
		SharedProbe: func(string) string { return "<probe stderr withheld in native fixture>" },
	})
}

func TestEffectNativeAllocationBaseline(t *testing.T) {
	requireEffectNativeCarrier(t)
	p, repo, base := managedWorktreeFixture(t)
	managedCommit(t, repo, "tracked-index-content")
	ws, err := p.Provision(t.Context(), ProvisionOpts{RepoURL: repo, TaskID: "native-scanner", RunID: "native-scan-run", Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Cleanup(context.Background(), ws) })
	allocation := parkEffectNativeAllocation(t, repo, base)
	ctx := nativeEffectContext(t, repo, base)
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	overlap := make(chan error, 1)
	go func() {
		_, err := executeObservedFixture(ctx, ctx, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		overlap <- err
	}()
	// Some Git versions' fsck reads the sibling's unfinished HEAD and cannot pass
	// until the allocator finishes. The baseline must then wait for the
	// allocator's lock; it may neither refuse nor accept the unfinished state.
	var overlapErr error
	returned, refused := false, false
	watchdog := time.After(60 * time.Second) // Hang watchdog only; receipts order progress.
	for !returned && !refused {
		select {
		case overlapErr = <-overlap:
			returned = true
		case <-watchdog:
			t.Fatal("hang watchdog: overlapping baseline neither returned nor recorded a refused command")
		case <-time.After(5 * time.Millisecond):
			refused = len(allocation.scan(t, ws.RootDir, false)) > 0
		}
	}
	allocation.assertHeld(t)
	records := allocation.records(t, ws.RootDir)
	allocation.release(t)
	if !returned {
		select {
		case overlapErr = <-overlap:
		case <-watchdog:
			t.Fatal("hang watchdog: baseline did not finish after the allocation settled")
		}
	}
	_, settledErr := executeObservedFixture(ctx, ctx, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	if settledErr != nil {
		t.Fatalf("settled baseline control failed: %v", settledErr)
	}
	var unavailable *ExternalEffectCheckError
	if overlapErr != nil && (!errors.As(overlapErr, &unavailable) || len(records) == 0) {
		t.Fatalf("UNMEASURED_OVERLAP_FAILURE: no native baseline command facts: %v", overlapErr)
	}
	switch {
	case overlapErr != nil:
		t.Errorf("EXPECTED_SUCCESS_AFTER_NATIVE_ALLOCATION: %v", overlapErr)
	case len(records) > 0:
		t.Log("NATIVE_BASELINE_WAITED_FOR_ALLOCATION: the unlocked check was refused, the locked check passed")
	default:
		t.Log("NATIVE_CANDIDATE_TOLERATED: this Git's fsck does not read the prepared state")
	}
}

func TestEffectNativeDestinationAllocation(t *testing.T) {
	requireEffectNativeCarrier(t)
	pA, repoA, baseA := managedWorktreeFixture(t)
	managedCommit(t, repoA, "source-a-content")
	wsA, err := pA.Provision(t.Context(), ProvisionOpts{RepoURL: repoA, TaskID: "native-source-a", RunID: "native-a-run", Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pA.Cleanup(context.Background(), wsA) })
	_, repoB, baseB := managedWorktreeFixture(t)
	managedCommit(t, repoB, "foreign-b-old")
	old := worktreeCharacterizationGit(t, repoB, "rev-parse", "HEAD")
	worktreeCharacterizationGit(t, repoB, "update-ref", "refs/heads/foreign", old)
	managedCommit(t, repoB, "foreign-b-new")
	newID := worktreeCharacterizationGit(t, repoB, "rev-parse", "HEAD")
	for _, oid := range []string{old, newID} {
		cmd := exec.Command("git", "-C", wsA.RootDir, "cat-file", "-e", oid)
		var exit *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() <= 0 {
			t.Fatalf("foreign object was not exclusively in B: %v", err)
		}
	}
	worktreeCharacterizationGit(t, wsA.RootDir, "remote", "add", "destination-b", repoB)
	prepareEffectNativeShim(t, repoA, baseA, repoB, baseB)
	var allocation *effectNativeAllocation
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		worktreeCharacterizationGit(t, repoB, "update-ref", "refs/heads/foreign", newID)
		allocation = parkEffectNativeAllocation(t, repoB, baseB)
		return gate.StageOutput{}, nil
	}}
	ctx := nativeEffectContext(t, repoA, baseA, repoB, baseB)
	_, overlapErr := executeObservedFixture(ctx, ctx, engine, effectLease(wsA), wsA, ExternalEffectInvocation{Required: true})
	if allocation == nil {
		t.Fatalf("A engine never reached native B allocation: %v", overlapErr)
	}
	allocation.assertHeld(t)
	records := allocation.records(t, repoB)
	allocation.release(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	reader := &effectGraphReader{snapshot: &effectSnapshot{git: git, env: os.Environ(), destinations: []string{repoB}}}
	format := worktreeCharacterizationGit(t, wsA.RootDir, "rev-parse", "--show-object-format")
	for _, oid := range []string{old, newID} {
		ids, err := reader.resolveClosure(ctx, wsA.RootDir, effectDigest(repoB), oid, format)
		if err != nil || len(ids) == 0 {
			t.Fatalf("settled A-to-B closure control: %v", err)
		}
	}
	if overlapErr != nil && len(records) == 0 {
		t.Fatalf("UNMEASURED_OVERLAP_FAILURE: recovery has no native B scan failure: %v", overlapErr)
	}
	if overlapErr == nil {
		t.Log("NATIVE_CANDIDATE_TOLERATED: B fallback succeeded; no measured RED cause")
	}
	if overlapErr != nil {
		t.Errorf("EXPECTED_DISJOINT_SUCCESS_DURING_B_ALLOCATION: %v", overlapErr)
	}
}
