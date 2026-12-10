package profiletest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type OwnerSelection struct {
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
type OwnerDiagnostics struct {
	mu   sync.Mutex
	data []byte
}

func (o *OwnerDiagnostics) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func (o *OwnerDiagnostics) String() string { o.mu.Lock(); defer o.mu.Unlock(); return string(o.data) }
func OwnerCommand(ctx context.Context, mode string, selected OwnerSelection) (*exec.Cmd, error) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	if !filepath.IsAbs(binary) || filepath.Base(binary) != "owner.test" {
		return nil, errors.New("owner helper artifact unavailable")
	}
	selected.Plan.Data = append([]byte(nil), selected.Plan.Data...)
	raw, err := json.Marshal(struct {
		Version int    `json:"version"`
		Mode    string `json:"mode"`
		OwnerSelection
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
func OwnerBootstrap(ctx context.Context, path, root, worker string) (string, error) {
	return OwnerBootstrapCall(ctx, OwnerSelection{DBPath: path, ProjectRoot: root, WorkerID: worker}, 30*time.Second)
}
func OwnerBootstrapCall(ctx context.Context, selected OwnerSelection, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd, err := OwnerCommand(ctx, "bootstrap", selected)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "db_path": selected.DBPath, "project_root": selected.ProjectRoot, "worker_id": selected.WorkerID})
	if err != nil {
		return "", err
	}
	var input bytes.Buffer
	request := transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: uuid.NewString(), Params: raw}
	if err = transport.NewWriter(&input).WriteFrame(request); err != nil {
		return "", err
	}
	cmd.Stdin = &input
	var output, stderr OwnerDiagnostics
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
	if response.Type != transport.TypeResponse || response.RequestID != request.RequestID || response.Error != nil || result.Version != 1 || result.Namespace == "" || !result.TerminalClosed {
		return "", errors.New("owner helper bootstrap acknowledgement invalid")
	}
	return result.Namespace, nil
}
func OwnerReadiness(ctx context.Context, limit time.Duration, stop func(), exchange func() error) error {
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
func OwnerLegacyServe(ctx context.Context, selected OwnerSelection) error {
	cmd, err := OwnerCommand(ctx, "serve", selected)
	if err != nil {
		return err
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func OwnerCompletion(reader *transport.Reader) error {
	// EOF on the protocol pipe is the helper's affirmative completion signal.
	// The bound kills a helper that never closes it; Wait still owns exit/reap.
	_, err := reader.ReadFrame()
	if err == nil {
		return errors.New("owner helper completion signal unavailable: unexpected frame")
	}
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("owner helper completion signal unavailable: %w", err)
	}
	return nil
}
