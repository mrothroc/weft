package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func main() {
	registry := pluginserver.NewRegistry()
	registerWorkerHandlers(registry)

	server := pluginserver.NewServer(
		"fake-cloud-worker",
		"1.0.0",
		[]string{daemonproto.ComponentDaemon},
		registry,
	)
	if err := server.Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// envWorkerLeaseMode selects what handleWorkerLease answers. Unset preserves the
// historical answer (NO_TASKS). The two malformed values produce exactly the
// partial-lease shapes public.DecodeWorkerLease refuses, so a host-side
// test can prove the worker rejects a malformed lease result BEFORE it acts on
// it: a token with no task id, and a task id with no token.
const envWorkerLeaseMode = "FAKE_WORKER_LEASE_MODE"

const (
	leaseModeMalformedMissingTask  = "malformed-missing-task"
	leaseModeMalformedMissingToken = "malformed-missing-token"
)

// envWorkerRecord names a file that receives one daemon method name per line for
// every request this fixture serves. It is the witness a host-side test uses to
// show that a refused lease produced no downstream delivery frame
// (worker_ack, worker_progress, worker_complete, worker_escalate) and no
// executor output. An empty value disables recording.
const envWorkerRecord = "FAKE_WORKER_RECORD"

var recordMu sync.Mutex

func recordWorkerMethod(method string) {
	path := os.Getenv(envWorkerRecord)
	if path == "" {
		return
	}
	recordMu.Lock()
	defer recordMu.Unlock()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 G703 -- test fixture: the path comes from the test harness.
	if err != nil {
		// A record path that cannot be written must be loud: the host-side test
		// treats this file as proof of absence, and a silent no-op would make an
		// unwritable path look like a clean refusal.
		_, _ = fmt.Fprintf(os.Stderr, "fake-cloud-worker: record %s: %v\n", method, err)
		return
	}
	_, _ = fmt.Fprintln(f, method)
	_ = f.Close()
}

func registerWorkerHandlers(registry *pluginserver.Registry) {
	register := func(method string, handler pluginserver.MethodHandler) {
		registry.Register(daemonproto.ComponentDaemon, method, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			recordWorkerMethod(method)
			return handler(ctx, params)
		})
	}

	register(daemonproto.MethodWorkerRegister, handleWorkerRegister)
	register(daemonproto.MethodWorkerMintCredential, handleWorkerMintCredential)
	register(daemonproto.MethodWorkerHeartbeat, handleWorkerHeartbeat)
	register(public.MethodWorkerLease, handleWorkerLease)
	register(daemonproto.MethodWorkerResolveRunBinding, func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerResolveRunBindingParamsForRecovery(raw); err != nil {
			return nil, err
		}
		return nil, public.ErrorWithKind("CONFLICT", "no acquisition was granted", "process_hold_conflict")
	})
	register(public.MethodWorkerProcessRecord, func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if _, err := public.DecodeWorkerProcessRecordParams(raw); err != nil {
			return nil, err
		}
		return nil, public.ErrorWithKind("CONFLICT", "no acquisition was granted", public.ErrorKindProcessRecordFailed)
	})
	register(public.MethodWorkerProcessRecoveryApply, func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		p, err := public.DecodeWorkerProcessRecoveryApplyParams(raw)
		if err != nil {
			return nil, err
		}
		kind := "process_hold_conflict"
		if p.Action == "read_receipt" {
			kind = public.ErrorKindProcessRecoveryReceiptNotFound
		}
		return nil, public.ErrorWithKind("NOT_FOUND", "no recovery hold or receipt exists", kind)
	})
	register(daemonproto.MethodWorkerRefresh, handleWorkerRefresh)

	for _, method := range []string{
		daemonproto.MethodWorkerAck,
		daemonproto.MethodWorkerProgress,
		daemonproto.MethodWorkerOutput,
		public.MethodWorkerComplete,
		public.MethodWorkerFail,
		public.MethodWorkerEscalate,
		daemonproto.MethodWorkerGateEvaluation,
	} {
		register(method, handleEmptyOK)
	}
}

func handleWorkerRegister(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.WorkerRegisterParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	workerID := p.Identity.WorkerID
	if workerID == "" {
		workerID = "fake-worker-1"
	}
	return marshalJSON(coreworker.RegisterResponse{
		WorkerID: workerID,
		Accepted: true,
	})
}

func handleWorkerMintCredential(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.WorkerMintCredentialParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if p.WorkerID == "" {
		p.WorkerID = "fake-worker-1"
	}
	return marshalCredentialResult(p.WorkerID, p.ScopeID)
}

func handleWorkerHeartbeat(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	return marshalJSON(coreworker.HeartbeatResponse{
		OK:         true,
		ServerTime: time.Now().UTC(),
	})
}

func handleWorkerLease(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := public.DecodeWorkerLeaseParamsForRecovery(raw); err != nil {
		return nil, err
	}
	// The malformed modes answer BEFORE any credential or network work so the
	// host-side test stays hermetic and the returned shape is unambiguous.
	switch mode := os.Getenv(envWorkerLeaseMode); mode {
	case "":
		// Historical behaviour (NO_TASKS) below.
	case leaseModeMalformedMissingTask:
		return marshalJSON(public.WorkerLeaseResult{LeaseToken: "fake-malformed-lease-token"})
	case leaseModeMalformedMissingToken:
		return marshalJSON(public.WorkerLeaseResult{TaskID: "fake-malformed-lease-task"})
	default:
		return nil, fmt.Errorf("fake-cloud-worker: unknown %s %q", envWorkerLeaseMode, mode)
	}

	rawCredential := os.Getenv(workercred.EnvCredentialVariable)
	var credential workercred.Credential
	if rawCredential != "" {
		if err := json.Unmarshal([]byte(rawCredential), &credential); err != nil {
			return nil, err
		}
	}

	// The C2 base URL is supplied by the e2e harness via WEFT_C2_URL/WEFT_API_URL
	// (it points at the test's local recorder, or — for the live run — the
	// operator's configured cloud). This is a throwaway test fixture, not
	// production code; the "variable URL" is the whole point of the test, so the
	// gosec G704 SSRF taint warning is not applicable here.
	base := firstNonEmpty(os.Getenv("WEFT_C2_URL"), os.Getenv("WEFT_API_URL"))
	if base != "" && credential.AccessToken != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/c2/tasks/next", nil) //nolint:gosec // test fixture: target URL is the test-controlled WEFT_C2_URL/WEFT_API_URL recorder
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+credential.AccessToken)
		req.Header.Set("X-BFF-Token", credential.AccessToken)
		req.Header.Set("X-Tenant-ID", credential.GetScope())
		req.Header.Set("X-Worker-ID", credential.WorkerID)
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // test fixture: target URL is the test-controlled WEFT_C2_URL/WEFT_API_URL recorder
		if err != nil {
			return nil, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	return nil, &transport.ProtocolError{Code: daemonproto.CodeNoTasks, Message: "no tasks available"}
}

func handleWorkerRefresh(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	var credential workercred.Credential
	if raw := os.Getenv(workercred.EnvCredentialVariable); raw != "" {
		if err := json.Unmarshal([]byte(raw), &credential); err != nil {
			return nil, err
		}
	}
	if credential.WorkerID == "" {
		credential.WorkerID = "fake-worker-1"
	}
	return marshalCredentialResult(credential.WorkerID, credential.GetScope())
}

func handleEmptyOK(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func marshalCredentialResult(workerID, tenantID string) (json.RawMessage, error) {
	expiry := time.Now().UTC().Add(time.Hour)
	accessToken, err := makeJWT(workerID, tenantID, expiry)
	if err != nil {
		return nil, err
	}
	refreshToken, err := makeJWT(workerID, tenantID, expiry.Add(time.Hour))
	if err != nil {
		return nil, err
	}
	return marshalJSON(struct {
		Credential struct {
			AccessToken       string            `json:"access_token"`
			AccessTokenExpiry time.Time         `json:"access_token_expiry"`
			RefreshToken      string            `json:"refresh_token"`
			WorkerID          string            `json:"worker_id"`
			ScopeID           string            `json:"scope_id"`
			Attributes        map[string]string `json:"attributes,omitempty"`
		} `json:"credential"`
	}{
		Credential: struct {
			AccessToken       string            `json:"access_token"`
			AccessTokenExpiry time.Time         `json:"access_token_expiry"`
			RefreshToken      string            `json:"refresh_token"`
			WorkerID          string            `json:"worker_id"`
			ScopeID           string            `json:"scope_id"`
			Attributes        map[string]string `json:"attributes,omitempty"`
		}{
			AccessToken:       accessToken,
			AccessTokenExpiry: expiry,
			RefreshToken:      refreshToken,
			WorkerID:          workerID,
			ScopeID:           tenantID,
			Attributes:        map[string]string{"scope_id": tenantID},
		},
	})
}

func makeJWT(workerID, tenantID string, expiry time.Time) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(map[string]any{
		"tenant_id": tenantID,
		"worker_id": workerID,
		"exp":       expiry.Unix(),
	})
	if err != nil {
		return "", err
	}
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString([]byte("sig")), nil
}

func marshalJSON(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
