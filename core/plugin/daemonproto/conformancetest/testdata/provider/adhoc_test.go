package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
)

type adhocSlot struct {
	ClaimsDigest, RequestDigest, Operation, Outcome string
	Receipt                                         json.RawMessage
}
type adhocLedger struct {
	Provenance map[string]daemonproto.AdhocVerificationKey `json:"provenance"`
	Slots      map[string]adhocSlot                        `json:"slots"`
	Operations map[string]string                           `json:"operations"`
	Guard      *daemonproto.AdhocEffectClaims              `json:"guard,omitempty"`
	Phase      string                                      `json:"phase"`
	Progress   int                                         `json:"progress"`
	Effects    int                                         `json:"effects"`
}
type adhocProvider struct {
	launch      daemonproto.AdhocLaunchBootstrap
	incarnation string
	attachments *daemonproto.AdhocIssuerAttachments
	mu          sync.Mutex
	path        string
	scope       daemonproto.AdhocEffectScope
	keys        map[string]daemonproto.AdhocVerificationKey
	now         func() time.Time
}

func (p *adhocProvider) load() (adhocLedger, error) {
	raw, err := os.ReadFile(p.path)
	if os.IsNotExist(err) {
		return adhocLedger{Provenance: map[string]daemonproto.AdhocVerificationKey{}, Slots: map[string]adhocSlot{}, Operations: map[string]string{}}, nil
	}
	var s adhocLedger
	if err != nil {
		return s, err
	}
	err = daemonproto.DecodeClosed(raw, &s)
	return s, err
}
func (p *adhocProvider) save(s adhocLedger) (err error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p.path), "transaction-")
	if err != nil {
		return err
	}
	defer func() {
		if cleanupErr := os.Remove(f.Name()); !os.IsNotExist(cleanupErr) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), p.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(p.path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
func fakeCancelResult(c daemonproto.AdhocCancelClaims, slot adhocSlot, historical bool) daemonproto.AdhocCancelResult {
	outcome := "already_committed"
	if slot.Outcome == "cancelled" {
		outcome = "cancelled"
	}
	return daemonproto.AdhocCancelResult{Version: 2, Historical: historical, Receipt: daemonproto.AdhocCancelReceipt{Version: 1, IssuerID: c.IssuerID, ReferenceID: c.ReferenceID, ReferenceClaimsDigest: c.ReferenceClaimsDigest, OperationID: c.OperationID, RequestDigest: c.RequestDigest, CancellationID: c.CancellationID, Outcome: outcome, Receipt: slot.Receipt}}
}
func (p *adhocProvider) transaction(method string, raw json.RawMessage) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.attachments == nil {
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return nil, err
		}
		p.incarnation = base64.RawURLEncoding.EncodeToString(nonce[:])
		p.attachments = daemonproto.NewAdhocIssuerAttachments(p.launch, p.incarnation, p.scope.Attachment())
	}
	if method == daemonproto.MethodTaskAdhocAttach {
		request, err := daemonproto.DecodeAdhocIssuerAttachment(raw)
		if err != nil {
			return nil, err
		}
		return p.attachments.Attach(request)
	}
	if method == daemonproto.MethodTaskAdhocContract {
		if _, err := daemonproto.DecodeAdhocContractParams(raw); err != nil {
			return nil, err
		}
		return daemonproto.NewAdhocContractResult(p.scope.Attachment(), p.incarnation), nil
	}
	p.keys = p.attachments.Bootstrap().Keys
	if len(p.keys) == 0 {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
	}
	if method == daemonproto.MethodTaskAdhocScope {
		q, e := daemonproto.DecodeAdhocScopeParams(raw)
		if e != nil {
			return nil, e
		}
		if q.ExpectedScope != p.scope.Attachment() || q.TaskRef != p.scope.TaskRef {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		return daemonproto.AdhocScopeResult{Version: 2, AdhocEffectScope: p.scope}, nil
	}
	s, err := p.load()
	if err != nil {
		return nil, err
	}
	var ref daemonproto.AdhocEffectReference
	var effect daemonproto.AdhocEffectParams
	var cancel daemonproto.AdhocCancelParams
	var checkTime func() error
	if method == daemonproto.MethodTaskAdhocCancel {
		cancel, err = daemonproto.DecodeAdhocCancelParams(raw)
		if err != nil {
			return nil, err
		}
		ref = cancel.Reference
		v, e := daemonproto.AuthenticateAdhocCancellation(cancel, daemonproto.AdhocEffectTrust{Scope: ref.Claims.AdhocEffectScope, Keys: p.keys})
		if e != nil {
			return nil, e
		}
		checkTime = func() error { return v.FirstUseAt(p.now(), 0) }
	} else {
		effect, err = daemonproto.DecodeAdhocEffectRequest(method, raw)
		if err != nil {
			return nil, err
		}
		ref = effect.Reference
		v, e := daemonproto.AuthenticateAdhocEffectReference(effect, daemonproto.AdhocEffectTrust{Scope: effect.Operation.Scope, Keys: p.keys})
		if e != nil {
			return nil, e
		}
		checkTime = func() error { return v.FirstUseAt(p.now(), 0) }
	}
	c := ref.Claims
	if c.Attachment() != p.scope.Attachment() {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	digest, err := daemonproto.AdhocReferenceClaimsDigest(c)
	if err != nil {
		return nil, err
	}
	trusted := p.keys[c.KeyID]
	if prior, exists := s.Provenance[c.KeyID]; exists && (prior.IssuerID != trusted.IssuerID || prior.IssuerEpoch != trusted.IssuerEpoch || prior.Audience != trusted.Audience || !bytes.Equal(prior.PublicKey, trusted.PublicKey)) {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	s.Provenance[c.KeyID] = trusted
	key := c.IssuerID + ":" + c.ReferenceID
	if slot, exists := s.Slots[key]; exists {
		if slot.ClaimsDigest != digest || slot.RequestDigest != c.RequestDigest || slot.Operation != c.OperationID {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
		}
		if method == daemonproto.MethodTaskAdhocCancel {
			return fakeCancelResult(cancel.Claims, slot, true), nil
		}
		if slot.Outcome == "cancelled" {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_cancelled")
		}
		var r daemonproto.AdhocEffectReceipt
		if err = daemonproto.DecodeClosed(slot.Receipt, &r); err != nil {
			return nil, err
		}
		return daemonproto.AdhocEffectResult{Version: 2, Historical: true, Receipt: r}, nil
	}
	if method == daemonproto.MethodTaskAdhocInspect {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_receipt_missing")
	}
	if _, used := s.Operations[c.IssuerID+":"+c.OperationID]; used {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	if err = checkTime(); err != nil {
		return nil, err
	}
	var response any
	slot := adhocSlot{ClaimsDigest: digest, RequestDigest: c.RequestDigest, Operation: c.OperationID, Outcome: "receipt"}
	if method == daemonproto.MethodTaskAdhocCancel {
		tombstone, e := daemonproto.NewAdhocCancellationTombstone(cancel, p.now())
		if e != nil {
			return nil, e
		}
		slot.Outcome = "cancelled"
		slot.Receipt, err = json.Marshal(tombstone)
		response = fakeCancelResult(cancel.Claims, slot, false)
	} else {
		if c.AdhocEffectScope != p.scope {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_stale")
		}
		phase := "active"
		if c.Kind == "reserve" {
			if s.Guard != nil {
				return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
			}
			s.Guard = &c
			s.Phase = "reserved"
			phase = "reserved"
		} else {
			if s.Guard == nil {
				return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_cross_lease")
			}
			if err = daemonproto.MatchAdhocReservation(*s.Guard, c); err != nil {
				return nil, err
			}
			if s.Phase == "closing" && c.Kind != "release" {
				return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_stale")
			}
			switch c.Kind {
			case "release":
				s.Guard = nil
				s.Phase = "closed"
				phase = "closed"
			case "complete", "fail", "escalate", "close":
				s.Phase = "closing"
				phase = "closing"
			default:
				s.Phase = "active"
			}
		}
		r, e := daemonproto.NewAdhocEffectReceipt(effect, phase, "")
		if e != nil {
			return nil, e
		}
		slot.Receipt, err = json.Marshal(r)
		response = daemonproto.AdhocEffectResult{Version: 2, Receipt: r}
		s.Effects++
		if c.Kind == "progress" {
			s.Progress++
		}
	}
	if err != nil {
		return nil, err
	}
	s.Slots[key] = slot
	s.Operations[c.IssuerID+":"+c.OperationID] = key
	if err = p.save(s); err != nil {
		return nil, err
	}
	return response, nil
}

// Both directions use the same public framing and closed typed ingress as a
// separately running stdio provider, without a host root-module dependency.
func (p *adhocProvider) invoke(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	var buffer bytes.Buffer
	if err := transport.NewWriter(&buffer).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: params, RequestID: "request"}); err != nil {
		return nil, err
	}
	raw, err := transport.NewReader(&buffer).ReadFrame()
	if err != nil {
		return nil, err
	}
	var request transport.Request
	if err = daemonproto.DecodeClosed(raw, &request); err != nil {
		return nil, err
	}
	value, err := p.transaction(request.Method, request.Params)
	response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID}
	if err != nil {
		if !errors.As(err, &response.Error) {
			return nil, err
		}
	} else {
		response.Result, err = json.Marshal(value)
		if err != nil {
			return nil, err
		}
	}
	if err = transport.NewWriter(&buffer).WriteFrame(response); err != nil {
		return nil, err
	}
	raw, err = transport.NewReader(&buffer).ReadFrame()
	if err != nil {
		return nil, err
	}
	if err = daemonproto.DecodeClosed(raw, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return response.Result, nil
}
func newExternalAdhocFixture(t *testing.T, launch daemonproto.AdhocLaunchBootstrap, i *conformancetest.AdhocIssuer) conformancetest.AdhocFixture {
	root := t.TempDir()
	p := &adhocProvider{path: filepath.Join(root, "provider-ledger.json"), scope: daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: "subject", TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: filepath.Join(root, "absent-host")}, launch: launch, now: func() time.Time { return i.Now }}
	return conformancetest.AdhocFixture{Scope: p.scope, Invoke: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return p.invoke(ctx, method, raw)
	}, Observe: func() conformancetest.AdhocObservation {
		p.mu.Lock()
		defer p.mu.Unlock()
		s, err := p.load()
		if err != nil {
			t.Fatal(err)
		}
		cancelled := 0
		for _, slot := range s.Slots {
			if slot.Outcome == "cancelled" {
				cancelled++
			}
		}
		return conformancetest.AdhocObservation{Progress: s.Progress, Effects: s.Effects, Slots: len(s.Slots), Cancelled: cancelled, Guard: s.Guard != nil}
	}, Restart: func() {
		p = &adhocProvider{path: p.path, scope: p.scope, launch: p.launch, now: p.now}
		if _, err := p.load(); err != nil {
			t.Fatal(err)
		}
	}, Relaunch: func(launch daemonproto.AdhocLaunchBootstrap) {
		p = &adhocProvider{path: p.path, scope: p.scope, launch: launch, now: p.now}
	}, HostResourcesAbsent: func() bool {
		_, err := os.Stat(p.scope.SourceRoot)
		return os.IsNotExist(err)
	}}
}
func TestAdhocConformance(t *testing.T) {
	conformancetest.RunAdhocEffects(t, func(t *testing.T, i *conformancetest.AdhocIssuer) conformancetest.AdhocFixture {
		launcher := conformancetest.NewAdhocLauncher(t, "provider")
		f := newExternalAdhocFixture(t, launcher.Bootstrap, i)
		keys := i.Keys("provider")
		attach := func() {
			launcher.Attach(t, f.Invoke, daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "provider", Keys: keys})
		}
		attach()
		f.SetKeys = func(next map[string]daemonproto.AdhocVerificationKey) { keys = next; attach() }
		restart := f.Restart
		f.Restart = func() { restart(); attach() }
		return f
	})
}
func TestAdhocReferenceLazyAttachmentConformance(t *testing.T) {
	conformancetest.RunAdhocIssuerAttachments(t, "provider", newExternalAdhocFixture)
}

func TestAdhocProviderDependencyBoundary(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-test", "-f", "{{.ImportPath}}", "./...")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range strings.Fields(string(raw)) {
		if strings.HasPrefix(path, "wefthq.dev/weft/") && !strings.HasPrefix(path, "wefthq.dev/weft/core/") {
			t.Fatalf("external provider reaches host dependency %s", path)
		}
	}
}
