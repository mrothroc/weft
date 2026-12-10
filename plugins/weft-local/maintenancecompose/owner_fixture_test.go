package maintenancecompose_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

const fixtureMarker = "GO_WEFT_TEST_M0_OWNER_HELPER"
const fixtureConfigEnv = "GO_WEFT_TEST_M0_OWNER_CONFIG"
const fixtureSelector = "^TestM0OwnerFixtureHelper$"
const fixtureBuildProbe = "pristine"

var fixtureOutput io.Writer = os.Stdout
var fixtureFaultOutput io.Writer = os.Stderr

type fixtureConfig struct {
	Fault       string                    `json:"fault,omitempty"`
	Version     int                       `json:"version"`
	Mode        string                    `json:"mode"`
	DBPath      string                    `json:"db_path"`
	ProjectRoot string                    `json:"project_root"`
	WorkerID    string                    `json:"worker_id"`
	Namespace   string                    `json:"namespace"`
	Plan        public.MaintenancePayload `json:"plan"`
}
type fixtureBootstrapRequest struct {
	Version     int    `json:"version"`
	DBPath      string `json:"db_path"`
	ProjectRoot string `json:"project_root"`
	WorkerID    string `json:"worker_id"`
}
type fixtureBootstrapResult struct {
	Version        int               `json:"version"`
	Namespace      string            `json:"namespace"`
	TerminalClosed bool              `json:"terminal_closed"`
	BuildProbe     string            `json:"build_probe"`
	BuildSettings  map[string]string `json:"build_settings"`
}

func fixtureEnabled(args []string, marker string) bool {
	if marker != "1" {
		return false
	}
	for _, arg := range args {
		if strings.TrimPrefix(arg, "-test.run=") == fixtureSelector && strings.HasPrefix(arg, "-test.run=") {
			return true
		}
	}
	return false
}
func TestMain(m *testing.M) {
	if fixtureEnabled(os.Args, os.Getenv(fixtureMarker)) {
		fixtureOutput = os.Stdout
		os.Stdout = os.Stderr
		os.Exit(m.Run())
	}
	os.Exit(runtimeenv.Run(m.Run))
}
func TestM0OwnerFixtureHelper(t *testing.T) {
	if !fixtureEnabled(os.Args, os.Getenv(fixtureMarker)) {
		t.Skip("owner fixture helper disabled: requires explicit helper mode and exact test selector")
	}
	if os.Getenv(runtimeenv.MarkerEnv) != "1" {
		t.Fatal("owner helper requires isolated parent")
	}
	if err := fixtureRun(t.Context(), os.Stdin, fixtureOutput, os.Getenv(fixtureConfigEnv)); err != nil {
		t.Fatal(err)
	}
	// Closing the protocol output affirms completed Serve/owner Close before the
	// race runtime's exit delay. Testing and race diagnostics retain stderr.
	output, ok := fixtureOutput.(*os.File)
	if !ok {
		t.Fatal("owner helper completion output unavailable")
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}

// The bootstrap schema and its decoder belong only to this test package.
func fixtureDecode(raw string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("owner fixture trailing configuration")
	}
	return nil
}
func fixtureRun(ctx context.Context, input io.Reader, output io.Writer, raw string) error {
	var cfg fixtureConfig
	if err := fixtureDecode(raw, &cfg); err != nil {
		return err
	}
	if cfg.Version != 1 {
		return errors.New("owner fixture version unsupported")
	}
	if cfg.Fault != "" && cfg.Fault != "ignore-eof" && cfg.Fault != "marker-channel" {
		return fixtureAckFault(ctx, input, output, cfg)
	}
	switch cfg.Mode {
	case "bootstrap":
		frame, err := transport.NewReader(input).ReadFrame()
		if err != nil {
			return err
		}
		var request transport.Request
		if err = fixtureDecode(string(frame), &request); err != nil {
			return err
		}
		if request.Type != transport.TypeRequest || request.Component != "fixture" || request.Method != "bootstrap" || request.RequestID == "" {
			return errors.New("owner fixture bootstrap envelope invalid")
		}
		var q fixtureBootstrapRequest
		if err = fixtureDecode(string(request.Params), &q); err != nil {
			return err
		}
		result, err := fixtureBootstrap(ctx, q)
		if err != nil {
			return err
		}
		body, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return transport.NewWriter(output).WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Result: body})
	case "serve":
		if err := fixturePaths(cfg.DBPath, cfg.ProjectRoot); err != nil {
			return err
		}
		if cfg.Namespace == "" {
			return errors.New("owner fixture namespace missing")
		}
		registry := pluginserver.NewRegistry()
		closeOwner, err := pluginserver.RegisterInactiveM0Handlers(registry, pluginserver.InactiveM0Selection{DBPath: cfg.DBPath, ProjectRoot: cfg.ProjectRoot, Namespace: cfg.Namespace, Plan: cfg.Plan})
		if err != nil {
			return err
		}
		defer func() {
			if e := closeOwner(); e != nil {
				fmt.Fprintln(os.Stderr, "owner fixture close:", e)
			}
		}()
		server := pluginserver.NewServer("inactive-m0", "test", []string{}, fixtureObservedDispatcher{registry: registry})
		serveErr := server.Serve(ctx, input, output)
		if cfg.Fault == "ignore-eof" && serveErr == nil {
			if _, err := fmt.Fprintln(fixtureFaultOutput, "OWNER_FIXTURE_FAULT_READY fault=ignore-eof"); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Hour):
				return errors.New("owner fixture ignored EOF expired")
			}
		}
		closeErr := closeOwner()
		if serveErr != nil || closeErr != nil {
			return errors.Join(serveErr, closeErr)
		}
		if cfg.Fault == "marker-channel" {
			// Channel calibration only; live H16 obtains its markers from real dispatch.
			for _, phase := range []string{"apply-returned", "recovery-returned"} {
				if err := fixturePersistenceMarker(phase, "m0a:"+public.MaintenanceBytesDigest([]byte("hb-h16-evidence-prepare"))); err != nil {
					return err
				}
			}
		}
		return nil
	default:
		return errors.New("owner fixture mode unsupported")
	}
}
func fixturePaths(path, root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("owner fixture paths must be canonical and absolute")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if resolved != root {
		return errors.New("owner fixture root alias refused")
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("owner fixture database outside project")
	}
	for _, name := range []string{"go.work", ".git"} {
		if _, e := os.Lstat(filepath.Join(root, name)); e == nil {
			return errors.New("owner fixture checkout destination refused")
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	metadata, err := os.Stat(filepath.Join(root, ".weft"))
	if err != nil {
		return fmt.Errorf("owner fixture project metadata missing: %w", err)
	}
	if !metadata.IsDir() {
		return errors.New("owner fixture project metadata is not a directory")
	}
	return nil
}
func fixtureBuildSettings() (map[string]string, error) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil, errors.New("owner fixture build information unavailable")
	}
	settings := map[string]string{"GoVersion": info.GoVersion, "-race": "false", "-tags": ""}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS", "GOARCH", "CGO_ENABLED", "-race", "-tags":
			settings[setting.Key] = setting.Value
		}
	}
	return settings, nil
}
func fixtureBootstrap(ctx context.Context, q fixtureBootstrapRequest) (fixtureBootstrapResult, error) {
	var empty fixtureBootstrapResult
	if q.Version != 1 || q.WorkerID == "" {
		return empty, errors.New("owner fixture bootstrap parameters invalid")
	}
	if err := fixturePaths(q.DBPath, q.ProjectRoot); err != nil {
		return empty, err
	}
	plugin, err := weftlocal.New(q.DBPath, weftlocal.WithProjectRoot(q.ProjectRoot))
	if err != nil {
		return empty, err
	}
	defer func() {
		if e := plugin.Close(); e != nil {
			fmt.Fprintln(os.Stderr, "owner fixture bootstrap cleanup:", e)
		}
	}()
	// Bootstrap deliberately initializes the fixture store. The leaser and
	// namespace lookup use that store, as does the later existing-only owner.
	caps := plugin.DaemonCapabilities()
	if err := caps.PrepareWorkerStoreWrite(ctx); err != nil {
		return empty, fmt.Errorf("initialize owner fixture store: %w", err)
	}
	leaser, err := caps.NewTaskLeaser(q.WorkerID, q.ProjectRoot, nil)
	if err != nil {
		return empty, err
	}
	namespace, err := leaser.DedupNamespaceID(ctx)
	if err != nil {
		return empty, err
	}
	closeErr := plugin.Close()
	if closeErr != nil {
		return empty, closeErr
	}
	closedLeaser, closedErr := caps.NewTaskLeaser(q.WorkerID, q.ProjectRoot, nil)
	if closedLeaser != nil || !errors.Is(closedErr, storeinit.ErrClosed) {
		return empty, errors.New("bootstrap Close did not terminate capability resolution")
	}
	settings, err := fixtureBuildSettings()
	if err != nil {
		return empty, err
	}
	return fixtureBootstrapResult{Version: 1, Namespace: namespace, TerminalClosed: true, BuildProbe: fixtureBuildProbe, BuildSettings: settings}, nil
}

// Observation only: preserve the real registry bytes and error on every path.
type fixtureObservedDispatcher struct{ registry *pluginserver.Registry }

func (d fixtureObservedDispatcher) HandleRequest(ctx context.Context, id, component, method string, params json.RawMessage) (json.RawMessage, error) {
	raw, err := d.registry.HandleRequest(ctx, id, component, method, params)
	if err != nil || component != "daemon" || (method != public.MethodMaintenanceProgress && method != public.MethodMaintenanceSessionState) {
		return raw, err
	}
	q, decodeErr := public.DecodeMaintenanceParams(method, params)
	if decodeErr != nil || q.OperationID != "m0a:"+public.MaintenanceBytesDigest([]byte("hb-h16-evidence-prepare")) {
		return raw, err
	}
	r, decodeErr := public.DecodeMaintenanceResponse(method, q, raw)
	if decodeErr != nil || len(r.Receipts) != 1 || r.Receipts[0].OperationID != q.OperationID {
		return raw, err
	}
	phase := ""
	if method == public.MethodMaintenanceProgress && q.Mode == "apply" {
		phase = "apply-returned"
	}
	if method == public.MethodMaintenanceSessionState {
		phase = "recovery-returned"
	}
	if phase != "" {
		// Delivery is checked by the parent; preserve the real result and error.
		_ = fixturePersistenceMarker(phase, q.OperationID)
	}
	return raw, err
}

// Faults corrupt only the test helper's acknowledgement phase, never an owner result.
func fixtureAckFault(ctx context.Context, input io.Reader, output io.Writer, cfg fixtureConfig) error {
	expected := map[string]string{"withhold-init-ack": "serve", "malformed-init-ack": "serve", "withhold-bootstrap-ack": "bootstrap", "malformed-bootstrap-ack": "bootstrap"}
	if expected[cfg.Fault] != cfg.Mode || expected[cfg.Fault] == "" {
		return errors.New("owner fixture fault mode unsupported")
	}
	frame, err := transport.NewReader(input).ReadFrame()
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(fixtureFaultOutput, "OWNER_FIXTURE_FAULT_READY fault=%s\n", cfg.Fault); err != nil {
		return err
	}
	if strings.HasPrefix(cfg.Fault, "withhold") {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Hour):
			return errors.New("owner fixture withheld acknowledgement expired")
		}
	}
	if cfg.Mode == "bootstrap" {
		var request transport.Request
		if err := fixtureDecode(string(frame), &request); err != nil {
			return err
		}
		return transport.NewWriter(output).WriteFrame(transport.Response{Type: "malformed-ack", RequestID: request.RequestID, Result: json.RawMessage(`{"version":1,"namespace":"malformed","terminal_closed":true}`)})
	}
	if err := transport.NewWriter(output).WriteFrame(transport.InitResponse{Type: "malformed-ack", ProtocolVersion: transport.ProtocolVersion}); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, input)
	return err
}

func fixturePersistenceMarker(phase, operation string) error {
	_, err := fmt.Fprintf(fixtureFaultOutput, "HELPER_REACHED: H16 owner=provider phase=%s operation=%s pid=%d\n", phase, operation, os.Getpid())
	return err
}
