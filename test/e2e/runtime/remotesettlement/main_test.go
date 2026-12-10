package remotesettlement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) {
	if path := os.Getenv("WEFT_SETTLEMENT_FIXTURE"); path != "" {
		if err := serveProvider(path); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	e2eutil.RunTests(m)
}

// The fake uses the production frame codec and strict operation decoders. It
// has a native document snapshot, no escalation SQLite handle or AtomicResolver.
func serveProvider(path string) error {
	p, err := receiptprovider.OpenSettlement(path, daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "r1", Question: "question", ExecutorName: "engine", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{"run_id": "prior-run"}})
	if err != nil {
		return err
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	for {
		raw, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var envelope transport.MessageEnvelope
		if err = json.Unmarshal(raw, &envelope); err != nil {
			return err
		}
		switch envelope.Type {
		case transport.TypeInit:
			if err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "settlement-fixture", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"daemon"}}); err != nil {
				return err
			}
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var request transport.Request
			if err = json.Unmarshal(raw, &request); err != nil {
				return err
			}
			ctx, cancel, err := transport.RequestContext(context.Background(), request)
			if err != nil {
				return err
			}
			var result json.RawMessage
			switch request.Method {
			case hostproto.MethodWorkerLiveness:
				var args hostproto.WorkerLivenessParams
				if err = daemonproto.DecodeClosed(request.Params, &args); err == nil {
					now := time.Now().UTC()
					result, err = json.Marshal(hostproto.WorkerLivenessResult{ProjectRoot: args.ProjectRoot, WorkerID: "fake-worker", Found: true, LastSeen: &now})
				}
			case "fixture_resolution_count":
				result, err = json.Marshal(map[string]int{"count": p.ResolutionCount()})
			case "fixture_rotate":
				err = p.RotateSnapshot()
				result = json.RawMessage(`{}`)
			default:
				result, err = p.Invoke(ctx, request.Method, request.Params)
			}
			cancel()
			response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Result: result}
			if err != nil {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) {
					pe = daemonproto.Error(transport.ProtocolCodeInternalFallback, "fixture operation failed")
				}
				response.Error = pe
				response.Result = nil
			}
			if err = writer.WriteFrame(response); err != nil {
				return err
			}
		}
	}
}
