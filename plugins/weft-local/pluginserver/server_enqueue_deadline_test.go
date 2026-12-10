package pluginserver_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestServerExpiredEnqueueNoRow(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plugin.Close(); err != nil {
			t.Error(err)
		}
	})
	registry := pluginserver.NewRegistry()
	components := pluginserver.RegisterPluginHandlers(registry, plugin)
	var input, output bytes.Buffer
	w := transport.NewWriter(&input)
	if err := w.WriteFrame(transport.InitMessage{Type: transport.TypeInit}); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{
		"run_contract_version": daemonproto.RunContractVersion,
		"request":              mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "subject", RequiredEngine: "engine", TaskSpec: []byte(`{"prompt":"work"}`), Contract: coreproto.EnqueueContract{ExecutionTimeout: "30m"}},
		"available_executors":  []string{"engine"},
	}
	if err := w.WriteFrame(map[string]any{"type": "request", "component": daemonproto.ComponentDaemon, "method": daemonproto.MethodEnqueue, "params": params, "request_id": "late", "deadline": timefmt.Format(time.Unix(1, 0))}); err != nil {
		t.Fatal(err)
	}
	if err := pluginserver.NewServer("weft-local", "1", components, registry).Serve(t.Context(), &input, &output); err != nil {
		t.Fatal(err)
	}
	r := transport.NewReader(&output)
	if _, err := r.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	frame, err := r.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err := json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	if response.RequestID != "late" || response.Error == nil || response.Error.Code != transport.ProtocolCodeTimeout {
		t.Fatalf("late enqueue response=%+v", response)
	}
	var rows int
	if err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("expired wire enqueue committed %d rows", rows)
	}
}
