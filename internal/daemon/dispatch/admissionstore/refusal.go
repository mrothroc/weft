package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/placement"
)

var ErrRefusalUnproven = errors.New("provider could not confirm a final refusal with inactive session and lease; inspect the occurrence and check provider support")

// RefusalReader routes a journal-derived lookup to its pinned owner. The
// validation callback checks the binding latch without provider I/O.
type RefusalReader func(context.Context, Record, daemonproto.DispatchRefusalReadParams) (json.RawMessage, func() error, error)

func refusalLookup(ctx context.Context, c *sql.Conn, v *RecoveryView) (daemonproto.DispatchRefusalReadParams, error) {
	r, s := v.Record, v.Submission
	var p daemonproto.DispatchRefusalReadParams
	// Redispatch requires an acknowledged reopen, scheduler admissions have
	// independent capacity and grant recovery. Neither is a bare enqueue.
	if r.Kind != "enqueue" || s.Outcome != "unknown" || s.Sealed || len(s.Effects) != 0 || s.RecoveryID != "" {
		return p, ErrConflict
	}
	if s.Generation < 0 || s.Generation == math.MaxInt64 || s.Named != nil || len(v.ProviderEvidence) != 0 ||
		s.Mode != "attested" || s.Contract != DedupContract || s.Namespace == "" {
		return p, ErrConflict
	}
	exposed := false
	d := digest(append([]byte(s.Namespace), s.Request...))
	for _, a := range v.Attempts {
		if a.RequestDigest != d || a.RunID != r.Run.RunID {
			return p, ErrConflict
		}
		switch a.Outcome {
		case "unknown", "pending":
			exposed = true
		case "rejected":
		default:
			return p, ErrConflict
		}
	}
	if !exposed {
		return p, ErrConflict
	}
	authority, err := readAuthority(ctx, c)
	if err != nil {
		return p, err
	}
	var parts []string
	if json.Unmarshal([]byte(r.Scope), &parts) != nil || len(parts) != 3 || r.Scope != scopedAuthority(authority, parts[1], r.Kind) {
		return p, ErrConflict
	}
	p = daemonproto.DispatchRefusalReadParams{Version: 1, Placement: r.Run.Placement, Namespace: s.Namespace, ProviderAdmissionKey: r.ProviderAdmissionKey, RunID: r.Run.RunID}
	var facts daemonproto.EnqueueAdmissionFacts
	if placement.Named(r.Run.Placement) {
		var frozen struct {
			Contract daemonproto.PlacementProviderContractResult
		}
		if s.Provider != nil || r.SessionRef != "" || json.Unmarshal(r.FrozenRequest, &frozen) != nil || frozen.Contract.Placement != p.Placement || frozen.Contract.DedupNamespaceID != p.Namespace {
			return p, ErrConflict
		}
		env, req, e := daemonproto.DecodePlacementEnqueueParams(s.Request, frozen.Contract)
		if e != nil {
			return p, ErrConflict
		}
		p.RequestDigest = env.RequestDigest
		facts = req.EnqueueAdmissionFacts
		var exists bool
		if err = c.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='dispatch_placement_terminal_observations')").Scan(&exists); err != nil {
			return p, err
		}
		if exists {
			_, found, e := readPlacementObservation(ctx, c, p.RunID, p.Namespace)
			if e != nil {
				return p, e
			}
			if found {
				return p, ErrConflict
			}
		}
	} else {
		r.ObservedRecoveryGeneration = s.Generation
		if _, _, err = providerControl(ctx, c, r); err != nil {
			return p, err
		}
		b := s.Provider.Binding
		fence := v.ProviderFence
		raw, _ := json.Marshal(b)
		if s.Provider.AcceptedReceipt != nil || s.Provider.Namespace != s.Namespace || fence == nil || fence.RunID != p.RunID || fence.Namespace != p.Namespace || fence.BindingDigest != digest(raw) || fence.Generation <= 0 || fence.ClaimID == "" {
			return p, ErrConflict
		}
		p.Binding = &b
		p.AcceptanceEffectID = s.Provider.AcceptanceEffectID
		p.RequestDigest, err = daemonproto.DispatchRequestDigest(s.Request)
		if err != nil || p.RequestDigest != s.Provider.RequestDigest {
			return p, ErrConflict
		}
		acceptance, e := daemonproto.DispatchAcceptanceDigest(b, p.RequestDigest)
		if e != nil || acceptance != s.Provider.AcceptanceDigest {
			return p, ErrConflict
		}
		facts, err = daemonproto.DecodeEnqueueAdmissionFacts(s.Request)
		if err != nil || facts.TaskID != b.TaskID {
			return p, ErrConflict
		}
	}
	if facts.AdmissionKey != p.ProviderAdmissionKey || facts.Run.RunID != r.Run.RunID || facts.Run.Placement != r.Run.Placement || facts.Run.PredecessorRunID != r.Run.PredecessorRunID || !facts.Run.DispatchedAt.Equal(r.Run.DispatchedAt) {
		return p, ErrConflict
	}
	raw, _ := json.Marshal(p)
	return daemonproto.DecodeDispatchRefusalReadParams(raw)
}

type refusalAudit struct {
	Operation      string `json:"operation"`
	Version        int    `json:"version"`
	Reason         string `json:"reason"`
	Plan           string `json:"plan"`
	Generation     int64  `json:"generation"`
	IdentityDigest string `json:"identity_digest"`
	Namespace      string `json:"namespace"`
	RunID          string `json:"run_id"`
	Decision       string `json:"decision"`
	DecisionDigest string `json:"decision_digest"`
	Final          bool   `json:"final_for_occurrence"`
	Session        string `json:"session"`
	Lease          string `json:"lease"`
}

func verifiedRefusal(raw json.RawMessage, current daemonproto.DispatchRefusalReadParams) (daemonproto.DispatchRefusalReadResult, error) {
	proof, err := daemonproto.DecodeDispatchRefusalReadResult(raw, current)
	if err != nil || proof.Decision != "refused" || !proof.FinalForOccurrence {
		return proof, ErrRefusalUnproven
	}
	if proof.Session == "active" {
		return proof, errors.New("provider session still active; cannot settle refusal")
	}
	if proof.Lease == "active" {
		return proof, errors.New("provider lease still active; cannot settle refusal")
	}
	if proof.Session != "inactive" || proof.Lease != "inactive" {
		return proof, ErrRefusalUnproven
	}
	return proof, nil
}

// SettleRefused preserves the attempt ledger. Only a durable provider veto
// covering even delayed deliveries can bridge the read and host commit.
func (s *Store) SettleRefused(ctx context.Context, sel RecoverySelector, actor, reason string, read RefusalReader) (view RecoveryView, err error) {
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" || read == nil {
		return view, ErrConflict
	}
	captured, err := s.recoverySnapshot(ctx, sel)
	if err != nil {
		return view, err
	}
	err = s.WithOccurrenceEffectLock(ctx, captured.Record, func() error {
		lookup := func(c *sql.Conn, v *RecoveryView) (daemonproto.DispatchRefusalReadParams, error) {
			if !sameRecoverySnapshot(&captured, v) {
				return daemonproto.DispatchRefusalReadParams{}, ErrConflict
			}
			return refusalLookup(ctx, c, v)
		}
		var p daemonproto.DispatchRefusalReadParams
		_, e := s.recoveryTransaction(ctx, sel, func(c *sql.Conn, _ Record, v *RecoveryView) error {
			var x error
			p, x = lookup(c, v)
			return x
		})
		if e != nil {
			return e
		}
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		raw, validate, e := read(bounded, captured.Record, p)
		if e != nil {
			return e
		}
		if bounded.Err() != nil {
			return bounded.Err()
		}
		if validate == nil {
			return ErrRefusalUnproven
		}
		view, e = s.recoveryTransaction(ctx, sel, func(c *sql.Conn, r Record, v *RecoveryView) error {
			current, x := lookup(c, v)
			if x != nil {
				return x
			}
			proof, x := verifiedRefusal(raw, current)
			if x != nil {
				return x
			}
			if x = validate(); x != nil {
				return x
			}
			identity, _ := json.Marshal(current)
			evidence := refusalAudit{
				Operation: "settle-refused", Version: 1, Reason: reason,
				Plan: v.Plan, Generation: v.Submission.Generation,
				IdentityDigest: digest(identity), Namespace: current.Namespace, RunID: current.RunID,
				Decision: proof.Decision, DecisionDigest: proof.DecisionDigest,
				Final: proof.FinalForOccurrence, Session: proof.Session, Lease: proof.Lease,
			}
			v.Submission.Generation++
			v.Submission.Outcome = "rejected"
			v.Submission.Sealed = true
			v.Submission.RefusalDigest = proof.DecisionDigest
			if x = saveSubmission(ctx, c, r, v.Submission); x != nil {
				return x
			}
			*v, x = recoveryView(ctx, c, r)
			if x != nil {
				return x
			}
			return appendAudit(ctx, c, v, actor, "complete", evidence)
		})
		return e
	})
	if err != nil {
		return RecoveryView{}, err
	}
	return publicRecoveryView(view), nil
}
