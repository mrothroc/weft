package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/auth"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	workercred "wefthq.dev/weft/internal/worker"
)

// The optional probe mode is a no-work provider, shared by protocol tests and
// isolated operator reproductions. It records routing metadata, never tokens.
type registrationProbeControl struct {
	EventsPath   string         `json:"events_path"`
	DeriveError  *string        `json:"derive_error"`
	TenantClaims map[string]any `json:"tenant_claims"`
	WorkerID     string         `json:"worker_id,omitempty"`
	MintScope    string         `json:"mint_scope,omitempty"`
}

func registrationProbeControlPath() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(executable), "probe.json"), nil
}
func readRegistrationProbeControl(path string) (registrationProbeControl, error) {
	var control registrationProbeControl
	raw, err := os.ReadFile(path)
	if err != nil {
		return control, err
	}
	err = json.Unmarshal(raw, &control)
	return control, err
}
func registrationProbeCredential(id, scope string) workercred.Credential {
	c := workercred.Credential{WorkerID: id, AccessToken: "fixture-access", RefreshToken: "fixture-refresh", AccessTokenExpiry: time.Now().Add(time.Hour)}
	c.SetScope(scope)
	return c
}
func registrationProbeEvent(control registrationProbeControl, method, event, id, root, scope string) error {
	if control.EventsPath == "" {
		return fmt.Errorf("probe event path is required")
	}
	raw, err := json.Marshal(map[string]string{"method": method, "event": event, "worker_id": id, "project_root": root, "scope_id": scope})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(control.EventsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

func serveRegistrationProbe(path string) error {
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	var held workercred.Credential
	if raw := os.Getenv(workercred.EnvCredentialVariable); raw != "" {
		if err := json.Unmarshal([]byte(raw), &held); err != nil {
			return err
		}
	}
	for {
		frame, err := reader.ReadFrame()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		kind, err := reader.PeekType(frame)
		if err != nil {
			return err
		}
		switch kind {
		case transport.TypeInit:
			err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "remote-worker", Version: "1.0.0", Components: []string{"daemon", "auth"}, ProtocolVersion: transport.ProtocolVersion})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var request transport.Request
			if err = json.Unmarshal(frame, &request); err != nil {
				return err
			}
			response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID}
			if request.Component == "plugin" && request.Method == transport.MethodPing {
				response.Result, err = json.Marshal(transport.NewPingResponse(time.Now()))
			} else {
				control, readErr := readRegistrationProbeControl(path)
				if readErr != nil {
					return readErr
				}
				value, protocolErr, callErr := registrationProbeRequest(control, request, &held)
				if callErr != nil {
					return callErr
				}
				response.Error = protocolErr
				if protocolErr == nil {
					response.Result, err = json.Marshal(value)
				}
			}
			if err == nil {
				err = writer.WriteFrame(response)
			}
		default:
			return fmt.Errorf("unexpected probe frame: %s", kind)
		}
		if err != nil {
			return err
		}
	}
}

func registrationProbeRequest(control registrationProbeControl, request transport.Request, held *workercred.Credential) (any, *transport.ProtocolError, error) {
	root := os.Getenv("WEFT_PROJECT_ROOT")
	id := held.WorkerID
	scope := held.GetScope()
	event := "request"
	var value any = map[string]any{}
	var refusal *transport.ProtocolError
	switch {
	case request.Component == "auth":
		switch request.Method {
		case "refresh":
			claims, err := json.Marshal(control.TenantClaims)
			if err != nil {
				return nil, nil, err
			}
			token := "fixture." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"
			value = auth.Session{IDToken: token, RefreshToken: "fixture-session-refresh", ExpiresAt: time.Now().Add(time.Hour)}
		case "status":
			value = map[string]any{"authenticated": true, "has_refresh_token": true}
		default:
			refusal = &transport.ProtocolError{Code: "METHOD_NOT_FOUND", Message: "unsupported fixture auth method"}
		}
	case request.Component == "daemon":
		switch request.Method {
		case daemonproto.MethodWorkerRegister:
			var params daemonproto.WorkerRegisterParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				return nil, nil, err
			}
			id = params.Identity.WorkerID
			scope = params.ScopeID
			if control.WorkerID != "" {
				id = control.WorkerID
			}
			root = params.Identity.Labels[coreworker.ProjectRootLabel]
			value = coreworker.RegisterResponse{WorkerID: id, Accepted: true, HeartbeatInterval: time.Second}
		case daemonproto.MethodWorkerMintCredential:
			var params daemonproto.WorkerMintCredentialParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				return nil, nil, err
			}
			id = params.WorkerID
			scope = params.ScopeID
			if control.MintScope != "" {
				scope = control.MintScope
			}
			value = daemonproto.WorkerMintCredentialResult{Credential: registrationProbeCredential(id, scope)}
		case daemonproto.MethodWorkerDeriveRootCredential:
			var params daemonproto.WorkerDeriveRootCredentialParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				return nil, nil, err
			}
			root = params.ProjectRoot
			if control.DeriveError != nil {
				refusal = &transport.ProtocolError{Code: "HANDLER_ERROR", Message: *control.DeriveError}
			} else {
				parent := held.WorkerID
				hash := sha256.Sum256([]byte("v1\x00" + strings.TrimSpace(parent) + "\x00" + strings.TrimSpace(root)))
				fingerprint := hex.EncodeToString(hash[:])[:16]
				id = strings.TrimSpace(parent) + ".root-" + fingerprint
				*held = registrationProbeCredential(id, held.GetScope())
				value = daemonproto.WorkerDeriveRootCredentialResult{Credential: *held, WorkerID: id, ParentWorkerID: parent, RootFingerprint: fingerprint}
			}
		case daemonproto.MethodWorkerHeartbeat:
			if id == "" {
				refusal = &transport.ProtocolError{Code: "UNAUTHORIZED", Message: "fixture worker credential required"}
			} else {
				event = "heartbeat-ready"
				value = coreworker.HeartbeatResponse{}
			}
		case coreproto.MethodWorkerLease:
			value = coreproto.WorkerLeaseResult{}
		case "worker_deregister":
		case daemonproto.MethodWorkerList:
			value = daemonproto.WorkerListResult{Workers: []daemonproto.WorkerListItem{}}
		case daemonproto.MethodWorkerRevokeCredential:
		case daemonproto.MethodWorkerRefreshStored:
			var params daemonproto.WorkerRefreshStoredParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				return nil, nil, err
			}
			id = params.WorkerID
			value = daemonproto.WorkerRefreshStoredResult{Credential: registrationProbeCredential(id, params.ScopeID)}
		default:
			refusal = &transport.ProtocolError{Code: "METHOD_NOT_FOUND", Message: "unsupported fixture daemon method"}
		}
	default:
		refusal = &transport.ProtocolError{Code: "METHOD_NOT_FOUND", Message: "unsupported fixture component"}
	}
	if err := registrationProbeEvent(control, request.Method, event, id, root, scope); err != nil {
		return nil, nil, err
	}
	return value, refusal, nil
}
