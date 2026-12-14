package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/scriptrun"
)

// Validation is a read-only registry operation. Never invoke Gate.Check here.
func gatesValidateBindingHandler(registry map[string]gate.Gate) MethodHandler {
	return bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var req struct {
			Name    string          `json:"gate_name"`
			Options json.RawMessage `json:"options"`
		}
		if err := jsonstrict.Decode(raw, &req, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)); err != nil {
			return nil, malformedGateEvidence(err)
		}
		g, ok := registry[req.Name].(interface{ validateBinding(json.RawMessage) error })
		if !ok {
			return nil, malformedGateEvidence(fmt.Errorf("selected evaluator does not support binding options"))
		}
		if err := g.validateBinding(req.Options); err != nil {
			if len(err.Error()) > 1024 {
				return nil, malformedGateEvidence(fmt.Errorf("invalid binding options"))
			}
			return nil, malformedGateEvidence(err)
		}
		return json.Marshal(map[string]any{"gate_name": req.Name, "valid": true})
	})
}

func (*scriptRunnerGate) validateBinding(raw json.RawMessage) error {
	input, err := scriptOptions(raw)
	if err != nil {
		return err
	}
	_, err = boundScriptPath(input.ScriptPath)
	return err
}
func boundScriptPath(path string) (string, error) {
	resolved, err := scriptrun.ValidatePath(path)
	if err != nil {
		return "", err
	}
	if !scriptExecutable(resolved) {
		return "", fmt.Errorf("script_path %q is not executable", path)
	}
	return resolved, nil
}

func scriptOptions(raw json.RawMessage) (scriptRunnerInput, error) {
	var input scriptRunnerInput
	obj, err := jsonstrict.Object(raw, nil)
	if err != nil {
		return input, err
	}
	for key := range obj {
		if !scriptRunnerEvidenceFields[key] {
			return input, fmt.Errorf("unknown binding option %q", key)
		}
	}
	path, ok := obj["script_path"]
	if !ok {
		return input, fmt.Errorf("%s", gatecatalog.ScriptPathRequired)
	}
	if json.Unmarshal(path, &input.ScriptPath) != nil || strings.TrimSpace(input.ScriptPath) == "" || strings.ContainsRune(input.ScriptPath, 0) {
		return input, fmt.Errorf("script_path must be a nonblank string")
	}
	if args, ok := obj["args"]; ok {
		var values []json.RawMessage
		if json.Unmarshal(args, &values) != nil || values == nil {
			return input, fmt.Errorf("args must be an array of strings")
		}
		for i, v := range values {
			var s *string
			if json.Unmarshal(v, &s) != nil || s == nil || strings.ContainsRune(*s, 0) {
				return input, fmt.Errorf("args[%d] must be a string", i)
			}
			input.Args = append(input.Args, *s)
		}
	}
	return input, nil
}
