package executor

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noopRootProvisioner satisfies Provisioner and does not remove its root.
// It does not implement TeardownVerifier. Used to show the persistent-shape
// false positive: Cleanup is a no-op and the directory remains.
type noopRootProvisioner struct{}

func (noopRootProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return nil, nil
}

func (noopRootProvisioner) Cleanup(context.Context, *Workspace) error {
	return nil
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// TestDoCleanup_PersistentProvisioner_NoTeardownWarning is the AC4 red test.
// A provisioner whose Cleanup does not remove the root must not emit
// "workspace teardown verification failed". Against current code the
// VerifyTeardown call is unconditional, so this fails.
func TestDoCleanup_PersistentProvisioner_NoTeardownWarning(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "uncommitted.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	buf := captureSlog(t)
	r := &RunnerRuntime{
		provisioner: noopRootProvisioner{},
		workspace:   &Workspace{RootDir: dir, Mode: "persistent"},
	}
	r.taskSource = &stubTaskSource{}
	r.ensureFinalizer(context.Background())
	if err := r.finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("persistent root was removed: %v", err)
	}
	logs := buf.String()
	if strings.Contains(logs, "workspace teardown verification failed") {
		t.Fatalf("persistent no-op provisioner emitted teardown warning:\n%s", logs)
	}
	if strings.Contains(logs, "workspace cleanup failed") {
		t.Fatalf("no-op Cleanup emitted cleanup-failed warning:\n%s", logs)
	}
}

// leakRootProvisioner removes nothing and reports a Cleanup error, but
// implements TeardownVerifier so a leftover ephemeral root must still warn.
type leakRootProvisioner struct{}

func (leakRootProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return nil, nil
}

func (leakRootProvisioner) Cleanup(context.Context, *Workspace) error {
	return os.ErrPermission
}

func (leakRootProvisioner) VerifiesTeardown() {}

var _ TeardownVerifier = leakRootProvisioner{}

func TestDoCleanup_EphemeralProvisioner_WarnsWhenRootRemains(t *testing.T) {
	dir := t.TempDir()
	buf := captureSlog(t)
	r := &RunnerRuntime{
		provisioner: leakRootProvisioner{},
		workspace:   &Workspace{RootDir: dir, Mode: ModeTmpdir},
	}
	r.taskSource = &stubTaskSource{}
	r.ensureFinalizer(context.Background())
	if err := r.finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("leak fixture root missing: %v", err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "workspace teardown verification failed") {
		t.Fatalf("ephemeral leftover root did not warn:\n%s", logs)
	}
	if !strings.Contains(logs, "workspace cleanup failed") {
		t.Fatalf("Cleanup error was not logged:\n%s", logs)
	}
}

// removedRootProvisioner is a verifier whose Cleanup actually deletes the root.
type removedRootProvisioner struct{}

func (removedRootProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return nil, nil
}

func (removedRootProvisioner) Cleanup(_ context.Context, ws *Workspace) error {
	return os.RemoveAll(ws.RootDir)
}

func (removedRootProvisioner) VerifiesTeardown() {}

func TestDoCleanup_EphemeralProvisioner_NoWarningWhenRemoved(t *testing.T) {
	parent := t.TempDir()
	dir, err := os.MkdirTemp(parent, "ephemeral-")
	if err != nil {
		t.Fatal(err)
	}
	buf := captureSlog(t)
	r := &RunnerRuntime{
		provisioner: removedRootProvisioner{},
		workspace:   &Workspace{RootDir: dir, Mode: ModeTmpdir},
	}
	r.taskSource = &stubTaskSource{}
	r.ensureFinalizer(context.Background())
	if err := r.finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("root still present after successful Cleanup: %v", err)
	}
	if strings.Contains(buf.String(), "workspace teardown verification failed") {
		t.Fatalf("successful removal still warned:\n%s", buf.String())
	}
}

// TestContainerProvisioner_DoesNotVerifyTeardown pins the production type.
// container Cleanup never removes a root (Provision does not create one;
// Cleanup always returns the Docker-unavailable error). Implementing
// TeardownVerifier would emit the same false teardown warning.
func TestContainerProvisioner_DoesNotVerifyTeardown(t *testing.T) {
	p, err := NewProvisioner(ModeContainer)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(TeardownVerifier); ok {
		t.Fatal("containerProvisioner implements TeardownVerifier; Cleanup never removes a root, so verifying it is the same false positive")
	}
}
