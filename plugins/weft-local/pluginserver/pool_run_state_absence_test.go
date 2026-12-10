package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/runcomposition"
)

func TestPoolRunStateAbsenceIsClassifiedBeforeRenewalDiagnostics(t *testing.T) {
	f := newUninitializedPoolStateFixture(t)
	logs := capturePoolRunStateLogs(t)

	p := poolRunStateLoadParams(f)
	_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, p))
	protocol, ok := err.(*transport.ProtocolError)
	if !ok || protocol == nil || protocol.Code != "NOT_FOUND" || protocol.Message != "run state not found" ||
		protocol.Details[daemonproto.ErrorKindDetailKey] != "run_state_not_found" {
		t.Fatalf("missing run state returned %T %v, want NOT_FOUND / run state not found / run_state_not_found", err, err)
	}

	var wire bytes.Buffer
	response := transport.Response{Type: transport.TypeResponse, RequestID: "load", Error: protocol}
	if err := transport.NewWriter(&wire).WriteFrame(response); err != nil {
		t.Fatal(err)
	}
	raw, err := transport.NewReader(&wire).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var decoded transport.Response
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Error == nil || decoded.Error.Code != "NOT_FOUND" || decoded.Error.Message != "run state not found" ||
		decoded.Error.Details[daemonproto.ErrorKindDetailKey] != "run_state_not_found" {
		t.Fatalf("missing run state classification changed on the wire: %s", raw)
	}

	binding := executor.LeaseBinding{ExecutionID: p.ExecutionID, TaskID: f.lease.TaskID, Lease: *p.Lease, Run: *p.Run}
	client := runcomposition.NewPoolRunStateStore(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return nil, decoded.Error
	}, binding)
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	if _, err := client.Load(ctx, p.RunID); !errors.Is(err, executor.ErrRunStateNotFound) {
		t.Fatalf("client load returned %v, want executor.ErrRunStateNotFound", err)
	}

	if warnings := poolRunStateRenewalWarnings(t, logs); len(warnings) != 0 {
		t.Fatalf("missing run state emitted %q: %v", poolRunStateRenewalWarning, warnings)
	}
}

func TestPoolRunStateProviderFailureStillReportsRenewalUnavailable(t *testing.T) {
	f := newUninitializedPoolStateFixture(t)
	// A directory at the database path makes SQLite fail the load permanently
	// while the separate lease store remains available.
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "daemon.db"), 0700); err != nil {
		t.Fatal(err)
	}
	logs := capturePoolRunStateLogs(t)

	_, err := f.b.handleRunState(t.Context(), redispatchRaceJSON(t, poolRunStateLoadParams(f)))
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol == nil || protocol.Code != "INTERNAL" || protocol.Message != "cannot confirm lease renewal" {
		t.Fatalf("provider failure returned %T %v, want INTERNAL / cannot confirm lease renewal", err, err)
	}

	warnings := poolRunStateRenewalWarnings(t, logs)
	if len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["phase"] != "renewal_provider" ||
		warnings[0]["caller"] != "mutation" {
		t.Fatalf("want one %q warning with phase renewal_provider and caller mutation, got %v", poolRunStateRenewalWarning, warnings)
	}
}

func newUninitializedPoolStateFixture(t *testing.T) *poolStateFixture {
	t.Helper()
	return newPoolStateFixture(t, poolStateLocation{skipInit: true})
}

func poolRunStateLoadParams(f *poolStateFixture) daemonproto.WorkerRunStateParams {
	p := f.params(0, "init")
	// WorkflowRunner.stageRecord uses load on first stage start, before init.
	p.Operation, p.RunID = "load", f.lease.Run.RunID
	p.ExpectedRevision, p.Mutation, p.Digest = nil, nil, ""
	return p
}

const poolRunStateRenewalWarning = "worker lease provider unavailable"

// Tests using this capture run serially because slog's default is process-wide.
func capturePoolRunStateLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	logs := new(bytes.Buffer)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

func poolRunStateRenewalWarnings(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var warnings []map[string]any
	decoder := json.NewDecoder(bytes.NewReader(logs.Bytes()))
	for {
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			if errors.Is(err, io.EOF) {
				return warnings
			}
			t.Fatalf("decode captured log: %v", err)
		}
		if record["msg"] == poolRunStateRenewalWarning {
			delete(record, "time")
			warnings = append(warnings, record)
		}
	}
}
