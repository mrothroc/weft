// Package adhocpolicy supplies the opaque policy port used by host dispatch unit
// tests. It does not claim issuer verification/native-store conformance: those
// tests use the real provider and the independent external-module provider.
package adhocpolicy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"sync"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type slot struct {
	digest    string
	receipt   json.RawMessage
	cancelled bool
}
type Provider struct {
	// Artifact customizes the first reply before the provider freezes it for replay.
	Artifact    func(daemonproto.AdhocEffectParams, *daemonproto.AdhocEffectReceipt) error
	mu          sync.Mutex
	scope       daemonproto.AdhocAttachmentScope
	incarnation string
	initErr     error
	apply       func(context.Context, daemonproto.AdhocEffectParams) (string, error)
	slots       map[string]slot
	operations  map[string]string
}

func New(scope daemonproto.AdhocAttachmentScope, apply func(context.Context, daemonproto.AdhocEffectParams) (string, error)) *Provider {
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	return &Provider{scope: scope, apply: apply, slots: make(map[string]slot), operations: make(map[string]string), incarnation: base64.RawURLEncoding.EncodeToString(raw), initErr: err}
}
func (p *Provider) Call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch method {
	case daemonproto.MethodTaskAdhocContract:
		if _, err := daemonproto.DecodeAdhocContractParams(raw); err != nil {
			return nil, err
		}
		if p.initErr != nil {
			return nil, p.initErr
		}
		return json.Marshal(daemonproto.NewAdhocContractResult(p.scope, p.incarnation))
	case daemonproto.MethodTaskAdhocScope:
		request, err := daemonproto.DecodeAdhocScopeParams(raw)
		if err != nil {
			return nil, err
		}
		if request.ExpectedScope != p.scope {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		return json.Marshal(daemonproto.AdhocScopeResult{Version: 2, AdhocEffectScope: p.scope.Task(request.TaskRef, "lifetime", "1")})
	case daemonproto.MethodTaskAdhocCancel:
		control, err := daemonproto.DecodeAdhocCancelParams(raw)
		if err != nil {
			return nil, err
		}
		c := control.Claims
		key := c.IssuerID + ":" + c.ReferenceID
		s, exists := p.slots[key]
		if !exists {
			tombstone, e := daemonproto.NewAdhocCancellationTombstone(control, time.Now().UTC())
			if e != nil {
				return nil, e
			}
			s.receipt, e = json.Marshal(tombstone)
			if e != nil {
				return nil, e
			}
			s.digest = c.ReferenceClaimsDigest
			s.cancelled = true
			p.slots[key] = s
			p.operations[c.IssuerID+":"+c.OperationID] = key
		}
		if s.digest != c.ReferenceClaimsDigest {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
		}
		outcome := "already_committed"
		if s.cancelled {
			outcome = "cancelled"
		}
		return json.Marshal(daemonproto.AdhocCancelResult{Version: 2, Historical: exists, Receipt: daemonproto.AdhocCancelReceipt{Version: 1, IssuerID: c.IssuerID, ReferenceID: c.ReferenceID, ReferenceClaimsDigest: c.ReferenceClaimsDigest, OperationID: c.OperationID, RequestDigest: c.RequestDigest, CancellationID: c.CancellationID, Outcome: outcome, Receipt: s.receipt}})
	}
	request, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
	if err != nil {
		return nil, err
	}
	c := request.Reference.Claims
	digest, err := daemonproto.AdhocReferenceClaimsDigest(c)
	if err != nil {
		return nil, err
	}
	operation, err := daemonproto.AdhocOperationDigest(request.Operation)
	if err != nil {
		return nil, err
	}
	if operation != c.RequestDigest || request.Operation.Scope.Attachment() != p.scope {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	key := c.IssuerID + ":" + c.ReferenceID
	if s, exists := p.slots[key]; exists {
		if digest != s.digest {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
		}
		if s.cancelled {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_cancelled")
		}
		var r daemonproto.AdhocEffectReceipt
		if err = daemonproto.DecodeClosed(s.receipt, &r); err != nil {
			return nil, err
		}
		return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: true, Receipt: r})
	}
	if method == daemonproto.MethodTaskAdhocInspect {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_receipt_missing")
	}
	if _, exists := p.operations[c.IssuerID+":"+c.OperationID]; exists {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	phase, effectErr := p.apply(ctx, request)
	refusal := ""
	if effectErr != nil {
		phase, refusal = "refused", effectErr.Error()
	}
	receipt, err := daemonproto.NewAdhocEffectReceipt(request, phase, refusal)
	if err != nil {
		return nil, err
	}
	if c.Kind == "reserve" && effectErr == nil {
		cmd, err := daemonproto.DecodeTaskAdhocCommand(request.Operation.Command)
		if err != nil {
			return nil, err
		}
		receipt.RecoverFailure = cmd.RecoverFailure
		if cmd.ClaimPolicy != nil || cmd.Fix != nil {
			receipt.ClaimResult = &daemonproto.AdhocClaimResult{Version: 1, Performed: true, Assessment: &daemonproto.ClaimAssessment{Outcome: "NOT_APPLICABLE", Reason: "fixture"}}
		}
		if cmd.Fix != nil {
			receipt.Fix = &daemonproto.FixAck{Version: 1, History: "history"}
		}
	}
	if c.Kind == "fail" && effectErr == nil {
		command, e := daemonproto.DecodeAdhocOperationCommand(request.Operation)
		if e != nil {
			return nil, e
		}
		receipt.Crash = command.Crash
	}
	if c.Kind == "artifact" && p.Artifact != nil {
		if err = p.Artifact(request, &receipt); err != nil {
			return nil, err
		}
	}
	if c.Kind == "escalate" && effectErr == nil {
		command, e := daemonproto.DecodeTaskAdhocCommand(request.Operation.Command)
		if e != nil {
			return nil, e
		}
		receipt.Event = command.Event
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	p.slots[key] = slot{digest: digest, receipt: encoded}
	p.operations[c.IssuerID+":"+c.OperationID] = key
	return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
}
