// A stdio daemon fixture for worker boot credential-derivation tests.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func main() {
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve() error {
	path, err := registrationProbeControlPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return serveRegistrationProbe(path)
	} else if !os.IsNotExist(err) {
		return err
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
			err = writer.WriteFrame(transport.InitResponse{
				Type: transport.TypeInitResponse, Name: "remote-worker", Version: "1.0.0",
				Components: []string{"daemon"}, ProtocolVersion: transport.ProtocolVersion,
			})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var req transport.Request
			if err := json.Unmarshal(frame, &req); err != nil {
				return err
			}
			resp := transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID}
			if req.Component == "plugin" && req.Method == transport.MethodPing {
				resp.Result, err = json.Marshal(transport.NewPingResponse(time.Now()))
			} else if req.Component == "daemon" && req.Method == daemonproto.MethodWorkerDeriveRootCredential {
				root := os.Getenv("WEFT_PROJECT_ROOT")
				if err := os.WriteFile(filepath.Join(root, "derive-request.json"), frame, 0o600); err != nil { //nolint:gosec // G703: test fixture; WEFT_PROJECT_ROOT is the host-set t.TempDir() root, not user input
					return err
				}
				data, readErr := os.ReadFile(filepath.Join(root, "derive-response.json")) //nolint:gosec // G703: test fixture; WEFT_PROJECT_ROOT is the host-set t.TempDir() root, not user input
				if readErr != nil {
					return readErr
				}
				if err := json.Unmarshal(data, &resp); err != nil {
					return err
				}
				resp.Type, resp.RequestID = transport.TypeResponse, req.RequestID
			} else {
				return fmt.Errorf("unexpected request: %s.%s", req.Component, req.Method)
			}
			if err == nil {
				err = writer.WriteFrame(resp)
			}
		default:
			return fmt.Errorf("unexpected frame type: %s", kind)
		}
		if err != nil {
			return err
		}
	}
}
