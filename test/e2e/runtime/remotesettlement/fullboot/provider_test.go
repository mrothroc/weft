//go:build unix

package fullboot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// bridge is the discovered executable's stdio endpoint. It forwards unchanged
// frames to one authority rather than constructing any host dispatch service.
func bridge(path string) error {
	conn, err := net.DialTimeout("unix", path, 5*time.Second) // #nosec G704 -- Fixed Unix transport to the parent fixture's owned private socket, never a network URL.
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	upstream, incoming := transport.NewWriter(conn), transport.NewReader(conn)
	for {
		raw, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var e transport.MessageEnvelope
		if err = json.Unmarshal(raw, &e); err != nil {
			return err
		}
		switch e.Type {
		case transport.TypeInit:
			err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "receipt-settlement", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"storage", "patterns", "daemon"}})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var req transport.Request
			if err = json.Unmarshal(raw, &req); err != nil {
				return err
			}
			if err = upstream.WriteFrame(req); err != nil {
				return err
			}
			reply, readErr := incoming.ReadFrame()
			if readErr != nil {
				return readErr
			}
			var response transport.Response
			if err = json.Unmarshal(reply, &response); err != nil {
				return err
			}
			err = writer.WriteFrame(response)
		default:
			return fmt.Errorf("unexpected fixture frame %s", e.Type)
		}
		if err != nil {
			return err
		}
	}
}

type ingress struct{ Peer, Component, Method string }
type authority struct {
	stop                func()
	mu                  sync.Mutex
	p                   *receiptprovider.Provider
	path, root          string
	trace               []ingress
	lose                bool
	stale               bool
	old                 json.RawMessage
	applied             bool
	substitutions       int
	correlationMismatch bool
}

func socketPath(path string) error {
	if len([]byte(path))+1 > len(syscall.RawSockaddrUnix{}.Path)/2 {
		return fmt.Errorf("fixture socket path too long: %s", path)
	}
	return nil
}

func startAuthority(t *testing.T, root string) (*authority, string) {
	t.Helper()
	// /tmp is the short platform parent; canonicalize before checking sun_path.
	dir, err := os.MkdirTemp("/tmp", "rs-")
	must(t, err)
	dir, err = filepath.EvalSymlinks(dir)
	must(t, err)
	must(t, os.Chmod(dir, 0700))
	path := filepath.Join(dir, "s")
	must(t, socketPath(path))
	listener, err := net.Listen("unix", path)
	must(t, err)
	a := &authority{path: filepath.Join(t.TempDir(), "native.json"), root: root, lose: true}
	a.p, err = receiptprovider.OpenSettlement(a.path)
	must(t, err)
	must(t, a.p.EnableRuntime(root))
	var wg sync.WaitGroup
	var connections sync.Map
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Store(c, c)
			wg.Add(1)
			go func() { defer wg.Done(); defer connections.Delete(c); defer func() { _ = c.Close() }(); a.serve(c) }()
		}
	}()
	var stopOnce sync.Once
	a.stop = func() {
		stopOnce.Do(func() {
			_ = listener.Close()
			<-done
			connections.Range(func(k, v any) bool { _ = k.(net.Conn).Close(); return true })
			wg.Wait()
			must(t, os.RemoveAll(dir))
		})
	}
	t.Cleanup(a.stop)
	return a, path
}
func (a *authority) serve(c net.Conn) {
	peer := uuid.NewString()
	reader, writer := transport.NewReader(c), transport.NewWriter(c)
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			return
		}
		var req transport.Request
		if json.Unmarshal(raw, &req) != nil {
			return
		}
		ctx, cancel, err := transport.RequestContext(context.Background(), req)
		if err != nil {
			return
		}
		result, err := a.invoke(ctx, peer, req)
		cancel()
		response := transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: result}
		if err != nil {
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) {
				pe = daemonproto.Error("INTERNAL", err.Error())
			}
			response.Error = pe
			response.Result = nil
		}
		if writer.WriteFrame(response) != nil {
			return
		}
	}
}
func (a *authority) invoke(ctx context.Context, peer string, req transport.Request) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.trace = append(a.trace, ingress{peer, req.Component, req.Method})
	marshal := func(v any) (json.RawMessage, error) { return json.Marshal(v) }
	if req.Method == transport.MethodPing {
		return marshal(transport.NewPingResponse(time.Now()))
	}
	if req.Component == "storage" && req.Method == "ping" {
		return marshal(map[string]bool{"ready": true})
	}
	if req.Method == "handle" {
		var v struct {
			Tool      string `json:"tool"`
			Arguments struct {
				Action string `json:"action"`
				Nonce  string `json:"nonce,omitempty"`
			} `json:"arguments"`
		}
		if err := daemonproto.DecodeClosed(req.Params, &v); err != nil {
			return nil, err
		}
		if v.Tool != "settlement_fixture" {
			return nil, errors.New("unknown fixture tool")
		}
		switch v.Arguments.Action {
		case "create":
			if err := a.p.CreateRuntimeTask(v.Arguments.Nonce); err != nil {
				return nil, err
			}
			return marshal(map[string]string{"nonce": v.Arguments.Nonce})
		case "inspect":
			r, err := a.p.RuntimeSnapshot()
			if err != nil {
				return nil, err
			}
			receipts, err := a.p.ResolutionReceipts()
			if err != nil {
				return nil, err
			}
			return marshal(observation{Runtime: r, Trace: a.trace, Resolutions: a.p.ResolutionCount(), Applied: a.applied, Substitutions: a.substitutions, CorrelationMismatch: a.correlationMismatch, Receipts: receipts})
		case "rotate_reopen":
			if err := a.p.RotateSnapshot(); err != nil {
				return nil, err
			}
			p, err := receiptprovider.OpenSettlement(a.path)
			if err != nil {
				return nil, err
			}
			a.p = p
			a.stale = true
			return marshal(map[string]bool{"reopened": true})
		case "deliver":
			return marshalResult(a.p.RuntimeControl(true, ""))
		case "barrier":
			return marshalResult(a.p.RuntimeControl(true, v.Arguments.Nonce))
		default:
			return nil, errors.New("unknown fixture action")
		}
	}
	switch req.Method {
	case hostproto.MethodRunContract, hostproto.MethodEnqueue,
		daemonproto.MethodDispatchLifecycleContract, daemonproto.MethodWorkSessionReserve, daemonproto.MethodWorkSessionRelease,
		daemonproto.MethodDispatchLifecycleOpen, daemonproto.MethodDispatchLifecycleRead, daemonproto.MethodDispatchLifecycleApply,
		daemonproto.MethodDispatchSettlementContract, daemonproto.MethodDispatchSettlementRead, daemonproto.MethodDispatchSettlementApply, daemonproto.MethodEscalationListPending:
		result, err := a.p.Invoke(ctx, req.Method, req.Params)
		if err != nil {
			return nil, err
		}
		if req.Method == daemonproto.MethodDispatchSettlementApply && a.lose {
			a.lose = false
			a.applied = true
			var v daemonproto.DispatchSettlementApplyParams
			if err = json.Unmarshal(req.Params, &v); err != nil {
				return nil, err
			}
			read := daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: v.Binding, Handle: v.Handle, ExpectedProviderNamespace: v.ExpectedProviderNamespace}
			raw, err := json.Marshal(read)
			if err != nil {
				return nil, err
			}
			a.old, err = a.p.Invoke(ctx, daemonproto.MethodDispatchSettlementRead, raw)
			if err != nil {
				return nil, err
			}
			return nil, errors.New("lost provider acknowledgement after native commit")
		}
		if req.Method == daemonproto.MethodDispatchSettlementRead && a.stale {
			var old, current daemonproto.DispatchSettlementReadResult
			if err := json.Unmarshal(a.old, &old); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(result, &current); err != nil {
				return nil, err
			}
			if old.Lifecycle.Handle == current.Lifecycle.Handle || old.Lifecycle.Binding != current.Lifecycle.Binding {
				return nil, errors.New("fault did not target only a changed response handle")
			}
			a.correlationMismatch = true
			a.stale = false
			a.substitutions++
			return append(json.RawMessage(nil), a.old...), nil
		}
		return result, nil
	default:
		return a.p.InvokeRuntime(ctx, peer, req.Method, req.Params)
	}
}
func marshalResult(err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.RawMessage(`{}`), nil
}
