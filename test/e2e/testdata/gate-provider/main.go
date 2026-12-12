// Fixture provider exercises transport only; it implements no domain gate.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
)

func main() {
	if filepath.Base(os.Args[0]) == "startup" {
		os.Exit(19)
	}
	r, w := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	if _, err := r.ReadFrame(); err != nil {
		return
	}
	_ = w.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "fixture", Version: "0.1.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"review", "gates", "storage"}})
	for {
		raw, err := r.ReadFrame()
		if err != nil {
			return
		}
		var req transport.Request
		if json.Unmarshal(raw, &req) != nil {
			return
		}
		if req.Type == transport.TypeShutdown {
			return
		}
		var params map[string]any
		_ = json.Unmarshal(req.Params, &params)
		payload, _ := params["project_data"].(map[string]any)
		mode, _ := payload["mode"].(string)
		name, _ := params["gate_name"].(string)
		response := transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID}
		if req.Method != "evaluate" {
			response.Result = json.RawMessage(`{}`)
			_ = w.WriteFrame(response)
			continue
		}
		switch {
		case filepath.Base(os.Args[0]) == "reject-approved-artifact" && name == "design_review":
			response.Result, response.Error = rejectApprovedArtifact(req.Params, name)
		case mode == "crash":
			os.Exit(23)
		case mode == "slow":
			time.Sleep(time.Second)
		case mode == "internal":
			response.Error = &transport.ProtocolError{Code: "INTERNAL_ERROR", Message: "fixture evaluator failed"}
		case mode == "unknown":
			response.Error = &transport.ProtocolError{Code: "UNKNOWN_GATE", Message: "fixture does not serve requested gate"}
		case mode == "unsupported":
			response.Error = &transport.ProtocolError{Code: "NOT_FOUND", Message: "no handler", Details: map[string]any{"error_kind": "method_not_found"}}
		case mode == "missing-passed":
			response.Result = json.RawMessage(`{"violations":[]}`)
		case mode == "null":
			response.Result = json.RawMessage(`null`)
		}
		if response.Error == nil && response.Result == nil {
			response.Result, _ = json.Marshal(map[string]any{"passed": mode != "fail", "gate_name": name, "violations": []any{}, "details": params})
		}
		if err := w.WriteFrame(response); err != nil {
			return
		}
	}
}

func rejectApprovedArtifact(params json.RawMessage, name string) (json.RawMessage, *transport.ProtocolError) {
	var request struct {
		ProjectData struct {
			Artifact executor.ArtifactStageOutput `json:"artifact"`
		} `json:"project_data"`
	}
	err := json.Unmarshal(params, &request)
	artifact := request.ProjectData.Artifact
	ack := artifact.Receipt
	if err != nil || ack.Phase != "publish" || ack.Receipt == "" || ack.Review != "approved" ||
		!ack.LifecycleAcknowledged || !ack.LifecycleSatisfied || len(artifact.Inputs) != 1 ||
		artifact.Inputs[0].StoredRef != ack.StoredRef || artifact.Inputs[0].Revision == ack.Revision {
		return nil, &transport.ProtocolError{Code: "INVALID_PARAMS", Message: "fixture requires a durable approval replacing the pinned input"}
	}
	result, _ := json.Marshal(map[string]any{
		"gate_name": name,
		"passed":    false,
		"reason":    "reviewed approved revision " + ack.Revision,
		"violations": []gate.Violation{{Type: "fixture", Severity: "HIGH",
			Description: "Explain how the author verifies the approved revision"}},
	})
	return result, nil
}
