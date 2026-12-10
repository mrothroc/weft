package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
)

func TestPluginWorkerRenewalStrictAcknowledgment(t *testing.T) {
	for _, kind := range []string{"valid", "missing", "wrong_ref", "zero", "expired", "missing_method"} {
		t.Run(kind, func(t *testing.T) {
			binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}
			ctx := executor.WithLeaseBinding(context.Background(), binding)
			backend := &pluginWorkerBackend{routeFn: func(ctx context.Context, method string, params, out any) error {
				if method != daemonproto.MethodWorkerRenew {
					t.Fatal("renewal routed wrong method")
				}
				p := params.(daemonproto.WorkerExecutionBinding)
				if p.ExecutionID != binding.ExecutionID || p.Lease == nil || *p.Lease != binding.Lease {
					t.Fatal("renewal lost execution binding")
				}
				if kind == "missing_method" {
					return daemonproto.Error("METHOD_NOT_FOUND", "unavailable")
				}
				result := out.(*worker.LeaseRenewal)
				now := time.Now().UTC()
				*result = worker.LeaseRenewal{Lease: binding.Lease, ServerTime: now, ExpiresAt: now.Add(time.Second)}
				switch kind {
				case "missing":
					*result = worker.LeaseRenewal{}
				case "wrong_ref":
					result.Lease.Generation = "2"
				case "zero":
					result.ExpiresAt = result.ServerTime
				case "expired":
					result.ExpiresAt = now.Add(-time.Second)
				}
				return nil
			}}
			renewer, ok := any(backend).(worker.LeaseRenewer)
			if !ok {
				t.Fatal("host backend does not implement worker_renew")
			}
			ack, err := renewer.RenewLease(ctx, binding.Lease)
			if kind == "valid" {
				if err != nil || ack.Lease != binding.Lease {
					t.Fatal("matching finite renewal refused: ", err)
				}
				return
			}
			if err == nil {
				t.Fatal("unusable renewal acknowledged")
			}
			if kind == "missing_method" && (!strings.Contains(err.Error(), "worker_renew") || !strings.Contains(err.Error(), "provider")) {
				t.Fatal("missing method refusal lacks provider and worker_renew")
			}
			_, err = renewer.RenewLease(ctx, executor.LeaseRef{Token: "row", Generation: "other"})
			if err == nil || errors.Is(err, context.Canceled) {
				t.Fatal("argument/binding mismatch not refused locally")
			}
		})
	}
}

func TestPluginWorkerRenewalRefusalNamesItsCause(t *testing.T) {
	const leaseLost = "worker refuses execution: lease lost"
	const renewalUnavailable = "worker refuses execution: renewal unavailable"
	binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}
	cases := []struct {
		name          string
		routeErr      error
		wantMsg       string
		wantReason    string
		wantCause     string
		wantLeaseLost bool
	}{
		{
			name:          "expired",
			routeErr:      daemonproto.Error(daemonproto.CodeLeaseExpired, "lease expired"),
			wantMsg:       leaseLost,
			wantReason:    "expired",
			wantLeaseLost: true,
		},
		{
			name: "renewal_refused",
			routeErr: daemonproto.LeaseLossError(executor.LeaseLoss{
				Reason:      executor.LeaseLossRenewalRefused,
				TaskID:      binding.TaskID,
				ExecutionID: binding.ExecutionID,
				Lease:       binding.Lease,
			}),
			wantMsg:       leaseLost,
			wantReason:    "renewal_refused",
			wantLeaseLost: true,
		},
		{
			name: "renewal_unavailable_loss",
			routeErr: daemonproto.LeaseLossError(executor.LeaseLoss{
				Reason:      executor.LeaseLossRenewalUnavailable,
				TaskID:      binding.TaskID,
				ExecutionID: binding.ExecutionID,
				Lease:       binding.Lease,
			}),
			wantMsg:       renewalUnavailable,
			wantLeaseLost: true,
		},
		{
			name:          "provider_unavailable",
			routeErr:      daemonproto.Error("INTERNAL", "cannot confirm lease renewal"),
			wantMsg:       renewalUnavailable,
			wantCause:     "cannot confirm lease renewal",
			wantLeaseLost: false,
		},
		{
			name:          "missing_method",
			routeErr:      daemonproto.Error("METHOD_NOT_FOUND", "unavailable"),
			wantMsg:       renewalUnavailable,
			wantLeaseLost: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			backend := &pluginWorkerBackend{routeFn: func(_ context.Context, method string, params, _ any) error {
				if method != daemonproto.MethodWorkerRenew {
					t.Fatalf("renewal routed %q, want %q", method, daemonproto.MethodWorkerRenew)
				}
				p := params.(daemonproto.WorkerExecutionBinding)
				if p.ExecutionID != binding.ExecutionID || p.Lease == nil || *p.Lease != binding.Lease {
					t.Fatal("renewal lost execution binding")
				}
				return tc.routeErr
			}}
			ctx := executor.WithLeaseBinding(t.Context(), binding)
			_, err := backend.RenewLease(ctx, binding.Lease)
			if err == nil || !strings.Contains(err.Error(), "worker_renew") || !strings.Contains(err.Error(), "provider") {
				t.Fatalf("RenewLease returned %v, want a worker_renew refusal naming the provider", err)
			}
			if !errors.Is(err, tc.routeErr) {
				t.Fatalf("RenewLease error %v lost the original route error", err)
			}
			if got := errors.Is(err, executor.ErrLeaseLost); got != tc.wantLeaseLost {
				t.Fatalf("RenewLease error %v matches ErrLeaseLost = %t, want %t", err, got, tc.wantLeaseLost)
			}

			// Unmarshal requires exactly one JSON record, so a second warning fails too.
			var record struct {
				Level       string `json:"level"`
				Message     string `json:"msg"`
				Method      string `json:"method"`
				Provider    string `json:"provider"`
				Reason      string `json:"reason"`
				TaskID      string `json:"task_id"`
				ExecutionID string `json:"execution_id"`
				Cause       string `json:"cause"`
			}
			if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
				t.Fatalf("expected one renewal log record: %v (logs: %q)", err, logs.String())
			}
			if record.Message != tc.wantMsg {
				t.Fatalf("log message = %q, want %q", record.Message, tc.wantMsg)
			}
			if record.Level != "WARN" || record.Method != daemonproto.MethodWorkerRenew || record.Provider != "none configured" {
				t.Fatalf("renewal warning has wrong level, method, or provider: %+v", record)
			}
			if tc.wantMsg == leaseLost {
				if record.Reason != tc.wantReason || record.TaskID != binding.TaskID || record.ExecutionID != binding.ExecutionID {
					t.Fatalf("lease loss warning has wrong reason or execution identity: %+v", record)
				}
			} else if record.Cause == "" || !strings.Contains(record.Cause, tc.wantCause) {
				t.Fatalf("renewal unavailable cause = %q, want a non-empty cause containing %q", record.Cause, tc.wantCause)
			}
		})
	}
}
