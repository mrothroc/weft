package wirecompat

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/result"
)

const (
	manifest = "plugin.json"
	command  = "TaskAdhocCommand"
	worker   = "worker_gate_evaluation"
	response = "result.Result"
)

// The worker envelope is host-internal. Compose its flat public parts
// against the published core, without importing today's host.
type workerParams struct {
	daemonproto.WorkerExecutionBinding
	Record executor.GateEvaluationRecord `json:"record"`
}

func strict(raw []byte, dst any) error {
	return jsonstrict.Decode(raw, dst, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
}

func decode(name string, raw []byte) error {
	var dst any
	var err error
	switch name {
	case manifest:
		m, err := plugin.ParsePackageManifest(raw)
		if err != nil {
			return err
		}
		daemon := m.Components.Get("daemon")
		if daemon == nil || !daemon.Enabled || len(daemon.Capabilities) != 2 || daemon.Capabilities[0].Name != "daemon:pool-admission-check" {
			return errors.New("missing daemon or existing capability")
		}
		cap := daemon.Capabilities[1]
		if cap.Name != "daemon:resolve-pool-options-v1" || cap.Category != "worker" || cap.Trust != "cloud" || cap.Composable {
			return errors.New("pool options capability changed")
		}
		return nil
	case command:
		_, err = daemonproto.DecodeTaskAdhocCommand(raw)
		dst = &daemonproto.TaskAdhocCommand{}
	case worker:
		var p workerParams
		err = daemonproto.DecodeParams(raw, &p, "worker")
		if err == nil {
			if p.Record.TaskID == "" {
				return errors.New("missing record.task_id")
			}
			return p.Record.ValidateDisputeAcknowledgements()
		}
		dst = &workerParams{}
	case response:
		var r result.Result
		if err := strict(raw, &r); err != nil {
			return err
		}
		if !r.Passed || r.GateName != "fixture" {
			return errors.New("expected passing gate result")
		}
		return result.ValidateDisputeAcknowledgements(r.DisputeAcknowledgements)
	default:
		return errors.New("unknown fixture")
	}
	// Lifecycle failures retain the rule but drop the path. Recover it
	// from the same bytes only when the strict decoder agrees.
	var pe *transport.ProtocolError
	if errors.As(err, &pe) && pe.Details["error_kind"] == "strict_json_upgrade_required" {
		if detail, ok := strict(raw, dst).(*jsonstrict.Error); ok && detail.Rule == pe.Details["rule"] {
			return detail
		}
	}
	return err
}

type declaration struct {
	Decoder string `json:"decoder_core"`
	Record  string `json:"record"`
	Path    string `json:"path"`
	Rule    string `json:"rule"`
	Reason  string `json:"reason"`
	Upgrade string `json:"upgrade"`
}

type policy struct {
	Current string        `json:"current_core"`
	Breaks  []declaration `json:"breaks"`
}

type key struct{ record, path string }
type exceptions map[key]declaration

var memberPath = regexp.MustCompile(`^\$(\.[a-zA-Z_][a-zA-Z0-9_]*)+$`)

func readPolicy(raw []byte, current, decoder string) (exceptions, error) {
	var p policy
	if err := jsonstrict.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Current != current || p.Breaks == nil {
		return nil, fmt.Errorf("expected current_core %s and breaks array, review the previous published pin", current)
	}
	rows := exceptions{}
	for i, row := range p.Breaks {
		k := key{row.Record, row.Path}
		if row.Decoder != decoder || row.Rule != "unknown_field" || !memberPath.MatchString(row.Path) ||
			(row.Record != command && row.Record != worker && row.Record != response) ||
			strings.TrimSpace(row.Reason) == "" || strings.TrimSpace(row.Upgrade) == "" || rows[k].Rule != "" {
			return nil, fmt.Errorf("invalid or duplicate breaks[%d] for %s", i, decoder)
		}
		rows[k] = row
	}
	return rows, nil
}

// Restrict removal to a single exact object path. Keep siblings as raw
// JSON so numbers and opaque evidence survive every retry.
func without(raw []byte, parts []string) ([]byte, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	child, ok := object[parts[0]]
	if !ok {
		return nil, errors.New("refused member absent")
	}
	if len(parts) == 1 {
		delete(object, parts[0])
	} else {
		updated, err := without(child, parts[1:])
		if err != nil {
			return nil, err
		}
		object[parts[0]] = updated
	}
	return json.Marshal(object)
}

func (rows exceptions) check(name string, raw []byte, report func(declaration)) error {
	for {
		err := decode(name, raw)
		var detail *jsonstrict.Error
		if !errors.As(err, &detail) || detail.Rule != "unknown_field" {
			return err
		}
		k := key{name, detail.Path}
		row, ok := rows[k]
		if !ok {
			typ := name
			if name == command && strings.HasPrefix(k.path, "$.gate.") || name == worker && strings.HasPrefix(k.path, "$.record.") {
				typ = "GateEvaluationRecord"
			}
			return fmt.Errorf("%s %w; remove the field or review a coordinated upgrade in breaks.json", typ, err)
		}
		raw, err = without(raw, strings.Split(row.Path[2:], "."))
		if err != nil {
			return err
		}
		delete(rows, k)
		report(row)
	}
}
