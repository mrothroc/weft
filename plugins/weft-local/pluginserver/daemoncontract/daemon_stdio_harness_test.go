package daemoncontract_test

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// daemonStdioSession bundles a long-lived store + SDLC services + a wired stdio
// client against a plugin server. It is the shared substrate for the daemon
// scheduler / dispatch test harnesses, which differ ONLY in which
// Register*Handlers they wire onto the "daemon" component.
type daemonStdioSession struct {
	servertest.StdioClient
	store   *sqlite.SQLiteStore
	taskSvc *service.TaskService
	projSvc *service.ProjectService
	relSvc  *service.ReleaseService

	// root is the plugin's project root: the directory the bundled plugin was
	// constructed with (weftlocal.WithProjectRoot). Tests that need a
	// project-local tier (a .weft/process.yaml override) write under it.
	root string
}

// registerDaemonHandlers wires one daemon-component bridge onto the registry and
// merges its advertised components. Each harness passes the specific
// Register*Handlers it exercises (scheduler vs dispatch).
type registerDaemonHandlers func(*pluginserver.Registry, *weftlocal.Plugin) ([]string, error)

// startDaemonStdioSession opens a temp SQLite store, builds the weft-local
// plugin, registers the base tool handlers plus the supplied daemon bridge,
// starts the stdio server over an in-memory pipe pair, performs the init
// handshake, and returns the wired session. All resources are cleaned up via
// t.Cleanup. This is the single definition of the daemon stdio test substrate.
func startDaemonStdioSession(t *testing.T, register registerDaemonHandlers) daemonStdioSession {
	t.Helper()
	root := t.TempDir()
	dbPath := root + "/test.db"
	store, err := sqlite.New(dbPath, root, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	components := pluginserver.RegisterPluginHandlers(registry, plugin)
	daemonComps, err := register(registry, plugin)
	if err != nil {
		t.Fatalf("register daemon handlers: %v", err)
	}
	components = pluginserver.MergeComponents(components, daemonComps)
	server := pluginserver.NewServer("weft-local", "0.1.0", components, registry)

	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(context.Background(), pluginIn, pluginOut) }()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)

	if err := hostWriter.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}
	if _, err := hostReader.ReadFrame(); err != nil {
		t.Fatalf("ReadFrame init response: %v", err)
	}

	t.Cleanup(func() {
		_ = hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
		}
	})

	return daemonStdioSession{
		StdioClient: servertest.NewStdioClient(t, hostWriter, hostReader),
		store:       store,
		taskSvc:     service.NewTaskService(service.DepsFromFullStore(store), service.WithCompletionDefinitions(service.NewWorkflowProcessDefinitionLookup(store, ""))),
		projSvc:     service.NewProjectService(store),
		relSvc:      service.NewReleaseService(store),
		root:        root,
	}
}

// Both external scheduler and lifecycle tests use the same real stdio writer.
func (h *daemonStdioSession) applyScheduler(a daemonproto.SchedulerAcquisition, c daemonproto.SchedulerLifecycleCommand) error {
	h.T.Helper()
	response := h.schedulerResponse(a, c)
	if response.Error != nil {
		return response.Error
	}
	_, e := daemonproto.DecodeSchedulerLifecycleApplyResult(response.Result)
	return e
}

func (h *daemonStdioSession) schedulerResponse(a daemonproto.SchedulerAcquisition, c daemonproto.SchedulerLifecycleCommand) transport.Response {
	return h.Call(daemonproto.MethodSchedulerLifecycleApply, h.schedulerRequest(a, c))
}
func (h *daemonStdioSession) schedulerRequest(a daemonproto.SchedulerAcquisition, c daemonproto.SchedulerLifecycleCommand) daemonproto.SchedulerLifecycleApplyParams {
	h.T.Helper()
	digest, err := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		h.T.Fatal(err)
	}
	return daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, Command: c, CommandDigest: digest, EffectID: uuid.NewString()}
}
func (h *daemonStdioSession) beginSchedulerSession(a daemonproto.SchedulerAcquisition) string {
	h.T.Helper()
	response := h.schedulerResponse(a, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: schedulerWirePtr("fixture")})
	result, err := daemonproto.DecodeSchedulerLifecycleApplyResult(servertest.MustResultBytes(h.T, response))
	if err != nil || result.Receipt.SessionID == nil {
		h.T.Fatal("scheduler session attachment refused", err)
	}
	return *result.Receipt.SessionID
}
