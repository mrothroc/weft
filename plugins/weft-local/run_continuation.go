package weftlocal

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (p *Plugin) RunContinuation(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	req, err := daemonproto.DecodeRunContinuationParams(raw)
	if err != nil {
		return nil, err
	}
	var a struct {
		Action  string             `json:"action"`
		ID      string             `json:"request_id"`
		Option  string             `json:"option"`
		Note    string             `json:"note"`
		Role    string             `json:"decided_by"`
		Version decisionField[int] `json:"contract_version"`
	}
	if req.Arguments != nil {
		if jsonstrict.Decode(req.Arguments, &a) != nil || a.ID != req.RequestID || a.Action != "answer" || a.Option == "" || a.Role != "human" {
			return nil, invalidParams("invalid continuation arguments")
		}
		if err = checkDecisionVersion(a.Version); err != nil {
			return nil, err
		}
	}
	result, err := p.humanDecisions().Continue(ctx, req, a.Option, a.Note, a.Role)
	if err != nil {
		_, err = decisionResult(nil, err)
		return nil, err
	}
	out, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	_, err = daemonproto.DecodeRunContinuationResult(out, req)
	return out, err
}
