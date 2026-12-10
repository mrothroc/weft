package app

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

// TestReceiptOldProviderProcess is a subprocess-only old daemon fixture. It uses
// core framing and serves the run contract but deliberately has no receipt calls.
func TestReceiptOldProviderProcess(t *testing.T) {
	ns := os.Getenv("WEFT_TEST_OLD_RECEIPT_NAMESPACE")
	if ns == "" {
		return
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "old-provider", Version: "1", Components: []string{"daemon"}, ProtocolVersion: transport.ProtocolVersion}); err != nil {
		t.Fatal(err)
	}
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			return
		}
		var req transport.Request
		if err = json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		if req.Type == transport.TypeShutdown {
			return
		}
		response := transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID}
		if req.Method == hostproto.MethodRunContract {
			response.Result, err = json.Marshal(hostproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: ns})
			if err != nil {
				t.Fatal(err)
			}
		} else {
			response.Error = daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "receipt method is unavailable", daemonproto.ErrorKindMethodNotFound)
		}
		if err = writer.WriteFrame(response); err != nil {
			t.Fatal(err)
		}
	}
}

func receiptOldProvider(t *testing.T, namespace string) *journalProtocolProvider {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransportNamed(binary, "old-provider", "-test.run=^TestReceiptOldProviderProcess$")
	tr.SetEnv("HOME", t.TempDir())
	tr.SetEnv("WEFT_HOME", t.TempDir())
	tr.SetEnv("WEFT_RUNTIME_DIR", t.TempDir())
	tr.SetEnv("WEFT_TEST_OLD_RECEIPT_NAMESPACE", namespace)
	if err = tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err = plugin.ExchangeHandshake(tr, slog.Default(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	return &journalProtocolProvider{transport: tr}
}

func TestReceiptOldProviderNegotiationRefusesRetainedOccurrence(t *testing.T) {
	for _, retained := range []bool{false, true} {
		name := "new"
		if retained {
			name = "retained"
		}
		t.Run(name, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			current, store := journalAppProvider(t, root)
			backend := receiptBackend(current)
			contract, err := backend.Contract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var run string
			if retained {
				characterizationSeedEscalation(t, root, "task")
				receiptExec(t, store.DB(), "UPDATE tasks SET status='escalated' WHERE id='task'")
				tr := &journalAppTransport{provider: current, store: store, fault: "lost_reopen_ack"}
				tool, _ := journalAppBindings(t, root, tr)
				firstRun, e := receiptRetry(t, tool.ForegroundDispatchService(nil), true)
				if e == nil {
					t.Fatal("unknown retained occurrence was not created")
				}
				run = firstRun
				receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='reopen'", 1)
			}
			if err = current.transport.Close(); err != nil {
				t.Fatal(err)
			}
			old := receiptOldProvider(t, contract.ProviderNamespace)
			tr := &journalAppTransport{provider: old, store: store}
			tool, _ := journalAppBindings(t, root, tr)
			service := tool.ForegroundDispatchService(nil)
			if retained {
				p, e := service.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model", Executor: "engine", AdmissionKey: "journal-key"}, dispatch.ConfigSnapshot{})
				err = e
				if e == nil {
					defer p.FinalizeSession(t.Context())
					_, err = p.Submit(t.Context())
				}
			} else {
				_, err = service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", Executor: "engine", AdmissionKey: "journal-key"}, dispatch.ConfigSnapshot{})
			}
			var refusal *dispatch.ProviderLifecycleUnavailableError
			if !errors.As(err, &refusal) || refusal.Reason() != daemonproto.ErrorKindLifecycleRequired || refusal.Retained != retained || !strings.Contains(refusal.Error(), "weft dispatch-recovery") {
				t.Fatalf("missing typed negotiated refusal: %T", err)
			}
			if retained && (refusal.RunID != run || refusal.AdmissionKey != "journal-key" || refusal.SessionID == "") {
				t.Fatal("old-provider refusal lost retained identity")
			}
			for _, method := range tr.methods {
				if method != hostproto.MethodRunContract && method != daemonproto.MethodDispatchLifecycleContract {
					t.Fatalf("old provider reached effect or guessed fallback: %s", method)
				}
			}
			if len(tr.methods) == 0 || tr.calls != 0 || tr.reopens != 0 {
				t.Fatal("negotiation was skipped or an effect repeated")
			}
			want := 0
			if retained {
				want = 1
			}
			receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_session_reservations", want)
			receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts", want)
			receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", 0)
		})
	}
}
