// A local-only remote-daemon fixture. It never opens a network connection.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func main() {
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func serve() error {
	root := os.Getenv("WEFT_PROJECT_ROOT")
	if root != "" {
		// Persist process entry BEFORE reading even the init frame. No token is recorded.
		// #nosec G703 -- test-only fixture; the harness supplies its isolated project root.
		f, err := os.OpenFile(filepath.Join(root, "remote-starts"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f, os.Getpid())
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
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
			err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "fixture-remote-worker", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"daemon", "storage"}})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var req transport.Request
			if err = json.Unmarshal(frame, &req); err != nil {
				return err
			}
			var result any
			switch req.Method {
			case transport.MethodPing:
				result = transport.NewPingResponse(time.Now())
			case daemonproto.MethodWorkerHeartbeat:
				result = worker.HeartbeatResponse{OK: true, ServerTime: time.Now()}
			case daemonproto.MethodWorkerRegister:
				result = worker.RegisterResponse{Accepted: true, WorkerID: "fixture-worker", HeartbeatInterval: time.Minute}
			case coreproto.MethodWorkerLease:
				selection, err := coreproto.DecodeWorkerLeaseParamsForRecovery(req.Params)
				if err != nil {
					return err
				}
				result = coreproto.WorkerLeaseResult{ProcessDrainVersion: selection.ProcessDrainVersion, ProcessHost: selection.ProcessHost, RunContractVersion: 1, Run: executor.RunBinding{RunID: "remote-fixture-run", Attempt: 1, DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: executor.LeaseRef{Token: "remote-fixture-lease", Generation: "grant"}}, TaskID: "remote-fixture-task", LeaseToken: "remote-fixture-lease", LeaseGeneration: "grant"}
			case daemonproto.MethodWorkerDeregister:
				result = map[string]any{}
			default:
				return fmt.Errorf("unexpected fixture method %s.%s", req.Component, req.Method)
			}
			raw, marshalErr := json.Marshal(result)
			if marshalErr != nil {
				return marshalErr
			}
			err = writer.WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw})
		default:
			return fmt.Errorf("unexpected frame %q", kind)
		}
		if err != nil {
			return err
		}
	}
}
