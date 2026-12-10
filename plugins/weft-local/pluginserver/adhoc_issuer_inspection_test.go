package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	wire "wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestIssuerContextLocalInspectionIdentityDeadline(t *testing.T) {
	root := t.TempDir()
	store, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	if _, err := sqlite.AdhocStoreID(ctx, store); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fixture did not produce the SQLite identity deadline: %v", err)
	}
	if _, err := readLocalAdhocAttachmentScope(ctx, store, "weft-local", root); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("scope lookup discarded its deadline: %v", err)
	}
	if _, err := localAdhocAttachmentScope(ctx, store, "weft-local", root); errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ordinary scope lookup changed its public refusal: %v", err)
	} else if protocol, ok := errors.AsType[*wire.ProtocolError](err); !ok || protocol.ErrorKind() != "adhoc_reference_provider_unavailable" {
		t.Fatalf("ordinary scope lookup refused with %v", err)
	}
}

func TestIssuerContextLocalInspectionStoreOpenTimeout(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "sdlc.db")
	store, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	if _, err := sqlite.NewInspectionContext(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inspection schema probe did not report the database deadline: %v", err)
	}
	_, err = inspectAdhocIssuerContract(ctx, json.RawMessage(`{"version":2}`), root, path, "unused")
	response := requestErrorResponse("request", err)
	if response.Error == nil || response.Error.Code != wire.ProtocolCodeTimeout || len(response.Error.Details) != 0 {
		t.Fatalf("restricted handler returned %v, wire error %v, want kindless TIMEOUT", err, response.Error)
	}
}

func TestIssuerContextLocalInspectionScopeParity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "sdlc.db")
	store, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := weftlocal.New(path, weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := provider.Close(); err != nil {
			t.Error(err)
		}
	}()
	registry := NewRegistry()
	RegisterTaskAdhocHandlers(registry, provider)
	normal, err := registry.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	expected, err := daemonproto.DecodeAdhocContractResult(normal)
	if err != nil {
		t.Fatal(err)
	}
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ServeAdhocIssuerInspection(ctx, root, path, "1.0.0", input, output) }()
	defer func() { _ = writer.Close(); _ = reader.Close(); _ = input.Close(); _ = output.Close() }() // Unblock both sides on assertion failure.
	send, receive := wire.NewWriter(writer), wire.NewReader(reader)
	if err = send.WriteFrame(wire.InitMessage{Type: wire.TypeInit, ProtocolVersion: wire.ProtocolVersion, Capabilities: wire.DefaultHostCapabilities()}); err != nil {
		t.Fatal(err)
	}
	if _, err = receive.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	if err = send.WriteFrame(wire.Request{Type: wire.TypeRequest, Component: "daemon", Method: daemonproto.MethodTaskAdhocContract, RequestID: "scope", Params: json.RawMessage(`{"version":2}`)}); err != nil {
		t.Fatal(err)
	}
	raw, err := receive.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response wire.Response
	if err = json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Error != nil {
		t.Fatal(response.Error)
	}
	actual, err := daemonproto.DecodeAdhocContractResult(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(actual.AdhocAttachmentScope)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(expected.AdhocAttachmentScope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("inspection derived a different provider scope")
	}
	t.Run("held_effect_without_runtime", func(t *testing.T) {
		db := store.(*sqlite.SQLiteStore).DB()
		leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(db, "holder", root, []string{"engine"})
		leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
		run := poolidentity.Admission()
		if err := leaser.Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: run, ProjectRoot: root, TaskID: "retained-task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
			t.Fatal(err)
		}
		grant, err := leaser.LeaseTask(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='held',
			external_effect_recovery_reason='runtime_locator_unavailable',
			external_effect_recovery_grant=json_object('QueueID',id,'Generation',lease_generation,'Attempt',run_attempt,'RunID',run_id,'Source',project_root,'TaskID',task_id,'RuntimeLocator',?)
			WHERE id=?`, filepath.Join(root, "missing-runtime"), grant.RowID); err != nil {
			t.Fatal(err)
		}
		request := wire.Request{Type: wire.TypeRequest, Component: "daemon", Method: daemonproto.MethodWorkspaceRecoveryHolds, RequestID: "held", Params: json.RawMessage(`{}`)}
		if err := send.WriteFrame(request); err != nil {
			t.Fatal(err)
		}
		raw, err := receive.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		var response wire.Response
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if response.Error != nil {
			t.Fatalf("held attempt missing from read-only inspection: %v", response.Error)
		}
		holds, err := daemonproto.DecodeWorkspaceRecoveryHolds(response.Result)
		if err != nil || len(holds.Holds) != 1 {
			t.Fatalf("could not decode one held attempt: %+v, %v", holds, err)
		}
		if hold := holds.Holds[0]; hold.RunID != run.RunID || hold.Reason != "runtime_locator_unavailable" || hold.LeaseGeneration != grant.LeaseGeneration {
			t.Errorf("unexpected held attempt: %+v", hold)
		}
		if strings.Contains(string(response.Result), grant.RowID) {
			t.Fatal("inspection exposed a bearer token")
		}
	})
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("inspection server failed to join")
	}
}

func TestIssuerContextLocalInspectionRefusesRedirectedOrMissingStore(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "real")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(target, "sdlc.db")
	if err := os.WriteFile(store, nil, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "aliased-store")
	if err := os.Symlink(store, alias); err != nil {
		t.Fatal(err)
	}
	redirected := filepath.Join(root, "aliased-directory")
	if err := os.Symlink(target, redirected); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, filepath.Join(redirected, "sdlc.db"), filepath.Join(target, "missing.db")} {
		var out bytes.Buffer
		if err := ServeAdhocIssuerInspection(t.Context(), root, path, "1.0.0", strings.NewReader(""), &out); err == nil {
			t.Errorf("inspection started with unsafe store %q", path)
		}
		if out.Len() != 0 {
			t.Errorf("inspection sent data before validating %q", path)
		}
	}
}
