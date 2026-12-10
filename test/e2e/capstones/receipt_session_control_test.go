//go:build unix

package capstones

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// sessionPreparation retains private owner proof without recording bearer DTOs in
// the concurrency reader's public diagnostic journal. Framing stays in transport.
type sessionPreparation struct {
	f         *concurrencyCapstone
	journal   *admissionstore.Store
	backend   daemonproto.DispatchLifecycleBackend
	params    daemonproto.WorkSessionReserveParams
	candidate admissionstore.Candidate
	grant     daemonproto.WorkSessionReserveResult
	record    admissionstore.Record
	epoch     daemonproto.DispatchLifecycleReadParams
}

func (*sessionPreparation) String() string     { return "private capstone session preparation" }
func (p *sessionPreparation) GoString() string { return p.String() }

func (f *concurrencyCapstone) prepareSession(task, label, predecessor string) *sessionPreparation {
	f.t.Helper()
	if f.reader == nil {
		f.reader = e2eutil.NewWorkerConcurrencyReader(f.t, f.env)
	}
	backend := mcp.NewProtocolLifecycleBackend(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(plugin.WithPrivateDiagnostics(ctx), 10*time.Second)
		defer cancel()
		reply, err := f.reader.Transport.Send(ctx, &plugin.Request{Type: transport.TypeRequest, Component: hostproto.ComponentDaemon, Method: method, Params: raw, RequestID: "session-control-" + uuid.NewString()})
		if err != nil {
			return nil, dispatch.SafeLifecycleDiagnostic(err)
		}
		if reply.Error != nil {
			return nil, dispatch.SafeLifecycleDiagnostic(reply.Error)
		}
		return reply.Result, nil
	})
	contract, err := backend.Contract(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	p := &sessionPreparation{f: f, journal: admissionstore.New(filepath.Join(f.env.Root, ".weft", "daemon.db")), backend: backend}
	p.params = daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: uuid.NewString(), ExpectedProviderNamespace: contract.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: task, RepoRoot: f.repoRoot, AgentID: "daemon:enqueue", ExecutionSource: "enqueue", Metadata: map[string]string{"probe": label}}}
	frozen, err := json.Marshal(map[string]string{"task_id": task, "root": f.repoRoot, "predecessor_run_id": predecessor})
	if err != nil {
		f.t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(frozen)
	if err != nil {
		f.t.Fatal(err)
	}
	p.candidate = admissionstore.Candidate{Scope: "capstone-session-control:" + f.repoRoot, Key: uuid.NewString(), Kind: "enqueue", Digest: digest, Placement: "pool", PredecessorRunID: predecessor, FrozenRequest: frozen}
	raw, err := json.Marshal(p.params)
	if err != nil {
		f.t.Fatal(err)
	}
	if err = p.journal.PrepareSession(f.t.Context(), p.candidate.Scope, p.candidate.Kind, p.candidate.Key, p.candidate.Digest, raw, time.Now()); err != nil {
		f.t.Fatal(err)
	}
	return p
}
func (p *sessionPreparation) reserveOpen() error {
	ctx := p.f.t.Context()
	return p.journal.WithPreparationLock(ctx, p.params.PreparationID, func() error {
		grant, err := p.backend.Reserve(ctx, p.params)
		if err != nil {
			return errors.Join(err, p.journal.RequestPreparationRelease(ctx, p.params.PreparationID, time.Now()))
		}
		p.grant = grant
		raw, err := json.Marshal(grant)
		if err != nil {
			return err
		}
		if err = p.journal.RecordReservation(ctx, p.params.PreparationID, raw, time.Now()); err != nil {
			return err
		}
		p.candidate.SessionRef = grant.SessionID
		record, created, err := p.journal.PublishPreparation(ctx, p.candidate, p.params.PreparationID, "", uuid.NewString)
		if err != nil {
			return err
		}
		if !created {
			return errors.New("session control did not publish a fresh run")
		}
		p.record = record
		intent, err := p.journal.BeginProviderEpoch(ctx, record)
		if err != nil {
			return err
		}
		opened, err := p.backend.Open(ctx, intent)
		if err != nil {
			return err
		}
		raw, err = json.Marshal(opened)
		if err != nil {
			return err
		}
		p.epoch, err = p.journal.RecordProviderHandle(ctx, record, intent, raw)
		if err != nil {
			return err
		}
		return p.read()
	})
}
func (p *sessionPreparation) mustOpen() *sessionPreparation {
	p.f.t.Helper()
	if err := p.reserveOpen(); err != nil {
		p.f.t.Fatal(err)
	}
	return p
}
func (p *sessionPreparation) read() error {
	snapshot, err := p.backend.Read(p.f.t.Context(), p.epoch)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	_, err = p.journal.SettleProviderSnapshot(p.f.t.Context(), p.record, p.epoch, raw)
	return err
}
func (p *sessionPreparation) abandon() {
	t := p.f.t
	t.Helper()
	sealed, err := p.journal.SealGuardedUnused(t.Context(), p.record, p.epoch)
	if err != nil || !sealed {
		t.Fatalf("owned explicit end could not seal unused run: %v", err)
	}
	for _, kind := range []string{"seal_rejected", "abandon"} {
		command, err := p.journal.GrantProviderEffect(t.Context(), p.record, p.epoch, daemonproto.DispatchLifecycleCommand{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.backend.Apply(t.Context(), command); err != nil {
			t.Fatal(err)
		}
		if err = p.read(); err != nil {
			t.Fatal(err)
		}
	}
	receipt := p.f.retainedSessionReceipt(p.record.Run.RunID, "abandon")
	// Exclusive preliminary ownership (design :129/:139): explicit fenced end closes only its exact run and session.
	if receipt.Binding != p.epoch.Binding || receipt.SessionClosure == nil || receipt.SessionClosure.SessionID != p.grant.SessionID || receipt.SessionClosure.RunID != p.record.Run.RunID || receipt.SessionClosure.PreparationID != p.params.PreparationID {
		t.Fatal("explicit fenced end lost exact owner proof")
	}
	session := p.f.session(p.params.Begin.TaskID, p.grant.SessionID)
	if session["status"] != "abandoned" || session["ended_at"] == nil || p.f.activeMap()[p.grant.SessionID] != "" || session["metadata"].(map[string]any)["terminal_reason"] != "submission_abandoned" {
		t.Fatal("explicit session end: owned session remains active or has implicit supersession provenance")
	}
}

// A refused preparation remains a durable release-pending intent. Recover it by
// exact reserve replay and conditional release before publishing a fresh owner.
func (p *sessionPreparation) releaseRefusedIntent() {
	t := p.f.t
	t.Helper()
	err := p.journal.WithPreparationLock(t.Context(), p.params.PreparationID, func() error {
		grant, err := p.backend.Reserve(t.Context(), p.params)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(grant)
		if err != nil {
			return err
		}
		if err = p.journal.RecordReservation(t.Context(), p.params.PreparationID, raw, time.Now()); err != nil {
			return err
		}
		released, err := p.backend.Release(t.Context(), daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: grant.PreparationID, SessionID: grant.SessionID, OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: grant.ProviderNamespace})
		if err != nil {
			return err
		}
		raw, err = json.Marshal(released)
		if err != nil {
			return err
		}
		return p.journal.RecordPreparationRelease(t.Context(), p.params.PreparationID, raw, time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
}

type liveSessionProof struct {
	owner, preparation, namespace, token, state, run string
	session                                          map[string]any
}

func (*liveSessionProof) String() string     { return "private live session proof" }
func (p *liveSessionProof) GoString() string { return p.String() }
func (f *concurrencyCapstone) liveSessionProof(task, session string) *liveSessionProof {
	f.t.Helper()
	p := &liveSessionProof{owner: session, session: map[string]any{}}
	row := f.session(task, session)
	for _, field := range []string{"id", "agent_id", "task_id", "repo_root", "execution_source", "status", "metadata", "ended_at"} {
		p.session[field] = row[field]
	}
	if row["status"] != "active" || row["agent_id"] == "" || row["metadata"] == nil {
		f.t.Fatal("live owner instrument is incomplete")
	}
	db := e2eutil.OpenCapstoneDBReadOnly(f.t, f.env.DBPath)
	if err := db.QueryRow(`SELECT preparation_id,provider_namespace,ownership_token,state,COALESCE(run_id,'') FROM dispatch_session_reservations WHERE session_id=?`, session).Scan(&p.preparation, &p.namespace, &p.token, &p.state, &p.run); err != nil {
		f.t.Fatal(err)
	}
	if p.preparation == "" || p.namespace == "" || p.token == "" || p.run == "" {
		f.t.Fatal("live owner lacks durable reservation/run proof")
	}
	return p
}
func (f *concurrencyCapstone) assertLiveOwner(task string, before *liveSessionProof) {
	f.t.Helper()
	after := f.liveSessionProof(task, before.owner)
	// Exclusive preliminary ownership (design :129/:139): refusal leaves owner, state and all metadata unchanged.
	if !reflect.DeepEqual(before, after) {
		f.t.Fatal("competing preparation changed live session owner/status/metadata")
	}
}
func (f *concurrencyCapstone) refuseSessionPreparation(task, label string, before *liveSessionProof) *sessionPreparation {
	f.t.Helper()
	attempt := f.prepareSession(task, label, before.run)
	err := attempt.reserveOpen()
	var pe *transport.ProtocolError
	// Exclusive preliminary ownership (design :129/:139) replaces a deliberately removed behaviour (implicit supersession).
	if err == nil || !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindSessionReserved {
		f.t.Fatalf("exclusive session reservation did not refuse implicit supersession: kind=%v granted=%t prior_status=%v", dispatch.SafeLifecycleDiagnostic(err), attempt.grant.SessionID != "", f.session(task, before.owner)["status"])
	}
	f.assertLiveOwner(task, before)
	return attempt
}
func (f *concurrencyCapstone) retainedSessionReceipt(run, kind string) daemonproto.DispatchLifecycleReceipt {
	f.t.Helper()
	var raw []byte
	db := e2eutil.OpenCapstoneDBReadOnly(f.t, f.env.DBPath)
	if err := db.QueryRow(`SELECT receipt FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind=?`, run, kind).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	receipt, err := daemonproto.DecodeDispatchLifecycleReceipt(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return receipt
}
func (p *sessionPreparation) assertSuccessor(previous *liveSessionProof, kind string) {
	t := p.f.t
	t.Helper()
	receipt := p.f.retainedSessionReceipt(previous.run, kind)
	view, err := p.journal.InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: p.record.Key, RunID: p.record.Run.RunID}, "test")
	if err != nil {
		t.Fatal(err)
	}
	// Exclusive preliminary ownership (design :129/:139): explicit receipt/predecessor lineage replaces implicit superseded metadata.
	if view.Record.Run.PredecessorRunID != previous.run || receipt.Binding.RunID != previous.run || receipt.Binding.SessionID != previous.owner || p.record.Run.RunID == previous.run || p.grant.SessionID == previous.owner || p.grant.OwnershipToken == previous.token || p.params.PreparationID == previous.preparation || view.Submission.Provider == nil || view.Submission.Provider.Binding != p.epoch.Binding {
		t.Fatal("fresh reservation lost receipt/predecessor lineage or reused private ownership")
	}
	session := p.f.session(p.params.Begin.TaskID, p.grant.SessionID)
	if session["status"] != "active" || p.f.activeMap()[p.grant.SessionID] != p.params.Begin.TaskID || session["metadata"].(map[string]any)["terminal_reason"] == "superseded" {
		t.Fatal("fresh reservation is not an independent active session")
	}
}
