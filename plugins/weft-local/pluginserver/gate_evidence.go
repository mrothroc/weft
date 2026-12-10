package pluginserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
)

// Derive these read-only field sets once, validating their types at package init
// so a programming error cannot become a panic on an evidence request.
var (
	workflowGateEvidenceFields = evidenceJSONFields(reflect.TypeFor[coreworker.WorkflowGateInput]())
	scriptRunnerEvidenceFields = evidenceJSONFields(reflect.TypeFor[scriptRunnerInput]())
)

func malformedGateEvidence(err error) error {
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		return bridgeError(err)
	}
	return &transport.ProtocolError{Code: transport.ProtocolCodeInvalid, Message: err.Error(), Details: map[string]any{"error_kind": "malformed_evidence"}}
}

// validateGateEvidence is the plugin-owned protocol contract. Semantic policy
// remains in Check; this boundary rejects inputs a gate would ignore or coerce.
func validateGateEvidence(name string, raw []byte) error {
	var object map[string]json.RawMessage
	if err := runevidence.StrictDecode(raw, &object, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return fmt.Errorf("evidence must be one JSON object: %w", err)
	}
	if object == nil {
		return fmt.Errorf("evidence must be a non-null JSON object")
	}

	switch name {
	case gatecatalog.DocsCurrent, gatecatalog.Verification, gatecatalog.AcceptanceCheck:
		_, err := decodeWorkflowGateEvidence(raw, nil)
		return err
	case gatecatalog.StochasticEvidence:
		if value, ok := object["evidence"]; ok {
			var s string
			if string(value) == "null" || json.Unmarshal(value, &s) != nil {
				return fmt.Errorf("evidence field must be a string")
			}
		}
	case gatecatalog.ScriptRunner:
		if _, err := decodeWorkflowGateEvidence(raw, scriptRunnerEvidenceFields); err != nil {
			return err
		}
		var input scriptRunnerInput
		if err := jsonstrict.Project(raw, &input, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			return err
		}
		if strings.TrimSpace(input.ScriptPath) == "" {
			return fmt.Errorf("script_runner is direct-invocation only: the worker supplies no script_path; provide a nonblank script_path through gate run evidence")
		}
		if args, ok := object["args"]; ok {
			var values []json.RawMessage
			if string(args) == "null" || json.Unmarshal(args, &values) != nil {
				return fmt.Errorf("args must be an array of strings")
			}
			for _, v := range values {
				var s string
				if string(v) == "null" || json.Unmarshal(v, &s) != nil {
					return fmt.Errorf("args must contain only strings")
				}
			}
		}
	}
	return nil
}

// decodeWorkflowGateEvidence owns catalog adaptation of the worker's wire
// contract. The producer's JSON tags are the field vocabulary; extensions name
// their own tags, never another copy of the standard context fields.
func decodeWorkflowGateEvidence(raw []byte, extensionFields map[string]bool) (coreworker.WorkflowGateInput, error) {
	var input coreworker.WorkflowGateInput
	var object map[string]json.RawMessage
	if err := runevidence.StrictDecode(raw, &object, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return input, fmt.Errorf("evidence must be one JSON object: %w", err)
	}
	if object == nil {
		return input, fmt.Errorf("evidence must be a non-null JSON object")
	}
	context := make(map[string]json.RawMessage, len(workflowGateEvidenceFields))
	for key, value := range object {
		if !workflowGateEvidenceFields[key] {
			if !extensionFields[key] {
				return input, fmt.Errorf("unknown evidence field %q", key)
			}
			continue
		}
		switch key {
		case "artifact":
			// Opaque string or structured output; preserve raw object bytes for strict parsing.
		case "workspace_managed":
			var managed bool
			if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, &managed) != nil {
				return input, fmt.Errorf("workspace_managed must be boolean")
			}
		case "workspace_snapshot":
			if err := validateSnapshotJSON(value); err != nil {
				return input, err
			}
		default:
			var text string
			if string(value) == "null" || json.Unmarshal(value, &text) != nil {
				return input, fmt.Errorf("%s must be a string", key)
			}
		}
		context[key] = value
	}
	contextJSON, err := json.Marshal(context)
	if err != nil {
		return input, err
	}
	if err := runevidence.StrictDecode(contextJSON, &input, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return input, err
	}
	if artifact, supplied := context["artifact"]; supplied {
		var text string
		if json.Unmarshal(artifact, &text) == nil && string(artifact) != "null" {
			input.Artifact = text
		} else {
			input.Artifact = json.RawMessage(artifact)
		}
	}
	if input.WorkspaceManaged && input.WorkspaceSnapshot == nil {
		return input, fmt.Errorf("workspace_managed requires non-null workspace_snapshot")
	}
	if !input.WorkspaceManaged && input.WorkspaceSnapshot != nil {
		return input, fmt.Errorf("workspace_snapshot requires workspace_managed=true")
	}
	if _, supplied := context["root"]; supplied && strings.TrimSpace(input.Root) == "" {
		return input, fmt.Errorf("root must be nonblank when supplied")
	}
	return input, nil
}

func evidenceJSONFields(typ reflect.Type) map[string]bool {
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == nil || typ.Kind() != reflect.Struct {
		panic(fmt.Sprintf("evidenceJSONFields requires a struct type, got %v", typ))
	}
	fields := make(map[string]bool)
	for _, name := range jsonstrict.KeysOf(typ) {
		fields[name] = true
	}
	return fields
}

// workflowGateEvidenceBytes keeps typed in-process callers on the same decoder.
// Nil Data means omitted context; a raw protocol null remains invalid evidence.
// A zero typed root historically means omitted; protocol root:"" does not.
func workflowGateEvidenceBytes(data any) ([]byte, error) {
	switch input := data.(type) {
	case nil:
		return []byte(`{}`), nil
	case coreworker.WorkflowGateInput:
		raw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		if input.Root == "" {
			var object map[string]json.RawMessage
			if err := runevidence.StrictDecode(raw, &object, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
				return nil, err
			}
			delete(object, "root")
			return json.Marshal(object)
		}
		return raw, nil
	case *coreworker.WorkflowGateInput:
		if input == nil {
			return nil, fmt.Errorf("input is nil")
		}
		return workflowGateEvidenceBytes(*input)
	}
	if raw, ok := rawEvidenceBytes(data); ok {
		return raw, nil
	}
	return nil, fmt.Errorf("unsupported evidence type %T", data)
}

func validateSnapshotJSON(raw []byte) error {
	// Required booleans must distinguish false from omitted/null.
	var wire struct {
		Managed   *bool                        `json:"managed"`
		Dirty     *bool                        `json:"dirty"`
		ResultRef *executor.WorkspaceResultRef `json:"result_ref"`
	}
	if err := runevidence.StrictDecode(raw, &wire); err != nil {
		return err
	}
	if wire.Managed == nil || !*wire.Managed || wire.Dirty == nil || wire.ResultRef == nil {
		return fmt.Errorf("workspace_snapshot requires managed=true, dirty and result_ref")
	}
	return nil
}
