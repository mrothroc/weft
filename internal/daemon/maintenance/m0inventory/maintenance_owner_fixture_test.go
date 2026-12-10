package m0inventory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/sqliteguard"
)

type ownerSelection struct {
	ParentContext context.Context           `json:"-"`
	CloseWithin   time.Duration             `json:"-"`
	OnJoin        func(*exec.Cmd, string)   `json:"-"`
	DBPath        string                    `json:"db_path"`
	ProjectRoot   string                    `json:"project_root"`
	Namespace     string                    `json:"namespace"`
	Plan          public.MaintenancePayload `json:"plan"`
	WorkerID      string                    `json:"worker_id,omitempty"`
	Fault         string                    `json:"fault,omitempty"`
	ReadyWithin   time.Duration             `json:"-"`
}
type ownerDiagnostics struct {
	mu   sync.Mutex
	data []byte
}

func (o *ownerDiagnostics) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func (o *ownerDiagnostics) String() string { o.mu.Lock(); defer o.mu.Unlock(); return string(o.data) }
func ownerCommand(ctx context.Context, mode string, selected ownerSelection) (*exec.Cmd, error) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	if !filepath.IsAbs(binary) || filepath.Base(binary) != "owner.test" {
		return nil, errors.New("owner helper artifact unavailable")
	}
	selected.Plan.Data = append([]byte(nil), selected.Plan.Data...)
	raw, err := json.Marshal(struct {
		Version int    `json:"version"`
		Mode    string `json:"mode"`
		ownerSelection
	}{1, mode, selected})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestM0OwnerFixtureHelper$") // #nosec G702 -- executes the owner helper test binary that TestMain built; the absolute path is validated (filepath.IsAbs, base owner.test) and the argv is a fixed -test.run selector, never a shell.
	cmd.Env = append(os.Environ(), "GO_WEFT_TEST_M0_OWNER_HELPER=1", "GO_WEFT_TEST_M0_OWNER_CONFIG="+string(raw))
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	return cmd, nil
}
func ownerBootstrap(ctx context.Context, path, root, worker string) (string, error) {
	return ownerBootstrapCall(ctx, ownerSelection{DBPath: path, ProjectRoot: root, WorkerID: worker}, 30*time.Second)
}
func ownerBootstrapCall(ctx context.Context, selected ownerSelection, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd, err := ownerCommand(ctx, "bootstrap", selected)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "db_path": selected.DBPath, "project_root": selected.ProjectRoot, "worker_id": selected.WorkerID})
	if err != nil {
		return "", err
	}
	var input bytes.Buffer
	if err = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: "owner-bootstrap", Params: raw}); err != nil {
		return "", err
	}
	cmd.Stdin = &input
	var output, stderr ownerDiagnostics
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	defer func() {
		if selected.OnJoin != nil {
			selected.OnJoin(cmd, stderr.String())
		}
	}()
	// Run owns Start/Wait and the phase deadline includes successful join.
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("owner helper bootstrap failed: %w stderr=%s", errors.Join(err, ctx.Err()), stderr.String())
	}
	frame, err := transport.NewReader(strings.NewReader(output.String())).ReadFrame()
	if err != nil {
		return "", err
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		return "", err
	}
	var result struct {
		Version        int    `json:"version"`
		Namespace      string `json:"namespace"`
		TerminalClosed bool   `json:"terminal_closed"`
	}
	if err = json.Unmarshal(response.Result, &result); err != nil {
		return "", err
	}
	if response.Type != transport.TypeResponse || response.RequestID != "owner-bootstrap" || response.Error != nil || result.Version != 1 || result.Namespace == "" || !result.TerminalClosed {
		return "", errors.New("owner helper bootstrap acknowledgement invalid")
	}
	return result.Namespace, nil
}
func ownerReadiness(ctx context.Context, limit time.Duration, stop func(), exchange func() error) error {
	if limit == 0 {
		limit = 20 * time.Second
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	done := make(chan error, 1)
	go func() { done <- exchange() }()
	select {
	case err := <-done:
		if err != nil {
			stop()
		}
		return err
	case <-ctx.Done():
		stop()
		<-done
		return ctx.Err()
	case <-timer.C:
		stop()
		<-done
		return errors.New("owner helper readiness deadline")
	}
}
func ownerLegacyServe(ctx context.Context, selected ownerSelection) error {
	cmd, err := ownerCommand(ctx, "serve", selected)
	if err != nil {
		return err
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func TestHandoffImageQueryUsesOwnerRequest(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "provider", "sdlc.db")
	namespace, err := ownerBootstrap(t.Context(), path, root, "query-fixture")
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	raw, err := json.Marshal(map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": "query-fixture", "source_fingerprint": "", "mapping_digest": "", "mappings": []any{map[string]any{"source_identity": identity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}}})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	payload := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	target := public.MaintenanceTarget{OwnerID: "provider", StoreID: namespace, Root: root}
	request := public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: target, Plan: public.MaintenancePlanRef{PlanID: "query-fixture", Digest: payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)}, SessionID: "query-fixture", Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid())}, Payload: payload, Prepare: true, Limit: 64, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	process := handoffProcess{t: t, selected: ownerSelection{DBPath: path, ProjectRoot: root, Namespace: namespace, Plan: payload}, target: target, discovery: request}
	err = process.WithEndpoint(t.Context(), func(endpoint m0inventory.M0Endpoint) error {
		prepared, err := endpoint.Call(t.Context(), public.MethodMaintenanceSessionState, request)
		if err != nil {
			return err
		}
		if len(prepared.Sources) != 1 {
			return errors.New("provider source not issued")
		}
		query, err := handoffImageQuery(prepared.Sources[0].SourceID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(query, prepared.Sources[0].SnapshotRequest) {
			return errors.New("handoff Snapshot query differs from owner-issued request")
		}
		copied, e := handoffImageQuery(prepared.Sources[0].SourceID, prepared.Sources...)
		if e != nil || !reflect.DeepEqual(copied, prepared.Sources[0].SnapshotRequest) {
			return errors.New("issued SnapshotRequest byte copy changed")
		}

		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
}

// Select the same proof view as each production owner's closed query codec.

func TestM0HelperAbsoluteLaunchExternal(t *testing.T) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	cmd, err := ownerCommand(t.Context(), "serve", ownerSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cmd.Path) || cmd.Path != binary || cmd.Args[0] != binary {
		t.Fatalf("helper launch path is not absolute: path=%q argv0=%q want=%q", cmd.Path, cmd.Args[0], binary)
	}
}
