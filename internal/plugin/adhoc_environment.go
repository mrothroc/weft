package plugin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"sync"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type adhocLaunchSigner struct {
	mu        sync.Mutex
	bootstrap daemonproto.AdhocLaunchBootstrap
	key       ed25519.PrivateKey
	sequence  uint64
	last      *daemonproto.AdhocIssuerAttachment
}

func AttachAdhocReferenceEnvironment(discovered []DiscoveredPlugin) {
	for index := range discovered {
		p := &discovered[index]
		if p.Env == nil {
			p.Env = make(map[string]string)
		}
		p.Env[daemonproto.AdhocReferenceBootstrapEnv] = ""
	}
}

// ApplyAdhocReferenceEnvironment supplies memory-only launch authentication.
// Generic boot never reads a journal, resolves authority storage or creates keys
// on disk. Persistent issuer context is authenticated only at actual ad hoc use.
func ApplyAdhocReferenceEnvironment(_ context.Context, manager *PluginManager, _ string) error {
	owner, ok := manager.PreferredDeclaredPluginForComponent("daemon")
	if !ok || owner.State != StateLoaded || owner.adhocLaunch != nil {
		return nil
	}
	setter, ok := owner.Transport.(EnvSetter)
	if !ok {
		return nil
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	var incarnation [32]byte
	if _, err = rand.Read(incarnation[:]); err != nil {
		return nil
	}
	bootstrap := daemonproto.AdhocLaunchBootstrap{Version: 2, HostIncarnation: base64.RawURLEncoding.EncodeToString(incarnation[:]), Audience: owner.Discovered.Manifest.Name, KeyID: base64.RawURLEncoding.EncodeToString(pub), PublicKey: pub}
	raw, err := json.Marshal(bootstrap)
	if err != nil {
		return nil
	}
	owner.adhocLaunch = &adhocLaunchSigner{bootstrap: bootstrap, key: key}
	if owner.Discovered.Env == nil {
		owner.Discovered.Env = make(map[string]string)
	}
	owner.Discovered.Env[daemonproto.AdhocReferenceBootstrapEnv] = string(raw)
	setter.SetEnv(daemonproto.AdhocReferenceBootstrapEnv, string(raw))
	return nil
}

// AdhocAuthorityCall attaches verified issuer context on the existing selected
// provider transport. A new child must answer with its new incarnation; neither
// lost delivery nor attachment recovery mints a replacement effect reference.
func (r *ComponentRouter) AdhocAuthorityCall(authority IssuerBootstrapReader, sourceRoot string, call func(context.Context, string, json.RawMessage) (json.RawMessage, error)) func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if r == nil || r.manager == nil {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
		}
		if err := r.ValidateBindings("adhoc_issuer_attachment"); err != nil {
			return nil, err
		}
		r.mu.RLock()
		owner := r.findProvider("daemon")
		r.mu.RUnlock()
		if owner == nil || owner.adhocLaunch == nil {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
		}
		keyID := ""
		switch method {
		case daemonproto.MethodTaskAdhocContract, daemonproto.MethodArtifactHookContract:
			// Read-only capability negotiation precedes artifact effect admission.
			// Artifact prepare/publish/read still use signed task_adhoc_apply.
			return call(ctx, method, params)
		case daemonproto.MethodTaskAdhocScope:
			if _, err := daemonproto.DecodeAdhocScopeParams(params); err != nil {
				return nil, err
			}
		case daemonproto.MethodTaskAdhocCancel:
			p, err := daemonproto.DecodeAdhocCancelParams(params)
			if err != nil {
				return nil, err
			}
			keyID = p.Claims.KeyID
		default:
			p, err := daemonproto.DecodeAdhocEffectRequest(method, params)
			if err != nil {
				return nil, err
			}
			keyID = p.Reference.Claims.KeyID
		}
		signer := owner.adhocLaunch
		signer.mu.Lock()
		err := func() error {
			if err := r.ValidateBindings("adhoc_issuer_attachment"); err != nil {
				return err
			}
			raw, err := call(ctx, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
			if err != nil {
				return err
			}
			contract, err := daemonproto.DecodeAdhocContractResult(raw)
			if err != nil {
				return err
			}
			root := sourceRoot
			public, err := BuildAdhocIssuerContext(ctx, authority, signer.bootstrap.Audience, root, contract, keyID)
			if err != nil {
				return err
			}
			claims := daemonproto.AdhocIssuerAttachmentClaims{Version: 1, HostIncarnation: signer.bootstrap.HostIncarnation, LaunchKeyID: signer.bootstrap.KeyID, ProviderIncarnation: contract.ProviderIncarnation, AdhocAttachmentScope: public.AdhocAttachmentScope, IssuerContext: public.IssuerContext}
			var attachment daemonproto.AdhocIssuerAttachment
			replay := false
			if signer.last != nil {
				claims.Sequence = signer.last.Claims.Sequence
				attachment, err = daemonproto.SignAdhocIssuerAttachment(claims, signer.key)
				if err != nil {
					return err
				}
				// Deterministic domain-separated signatures compare the complete
				// canonical control, after the fresh authority check above.
				replay = attachment.Signature == signer.last.Signature
			}
			if !replay {
				if signer.sequence == math.MaxUint64 {
					return daemonproto.AdhocReferenceFailure("adhoc_reference_recovery_required")
				}
				signer.sequence++
				claims.Sequence = strconv.FormatUint(signer.sequence, 10)
				attachment, err = daemonproto.SignAdhocIssuerAttachment(claims, signer.key)
				if err != nil {
					return err
				}
			}
			// Keep the attempted control too: a lost acknowledgement must be
			// recoverable by exact replay without changing any effect right.
			signer.last = &attachment
			raw, err = json.Marshal(attachment)
			if err != nil {
				return err
			}
			result, err := call(ctx, daemonproto.MethodTaskAdhocAttach, raw)
			if err != nil {
				return err
			}
			_, err = daemonproto.DecodeAdhocIssuerAttachmentResult(result, attachment)
			return err
		}()
		signer.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if err = r.ValidateBindings("adhoc_effect"); err != nil {
			return nil, err
		}
		return call(ctx, method, params)
	}
}
