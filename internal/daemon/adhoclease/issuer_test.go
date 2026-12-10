package adhoclease_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestAdhocReferenceAdmissionJournalReopensAfterCutover(t *testing.T) {
	f := newFixture(t)
	journal := admissionstore.New(f.config.Path)
	if _, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "after-cutover", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return "after-cutover" }); err != nil {
		t.Fatal(err)
	}
}

func issuerRequest(t *testing.T, f *fixture) (adhoclease.Grant, adhoclease.TaskBinding, adhoclease.TaskEffectRequest) {
	t.Helper()
	f.request.TaskRef = "subject"
	g := f.grant(t)
	b, err := f.store.RequestTaskBinding(t.Context(), g, "provider", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := f.store.ReferenceKeys(t.Context(), "provider")
	if err != nil {
		t.Fatal(err)
	}
	return g, b, adhoclease.TaskEffectRequest{VerificationKeys: keys, Scope: daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: "subject", TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: g.SourceRoot}, OperationID: "operation", Kind: "reserve", Command: json.RawMessage(`{}`)}
}

func TestAdhocReferenceNoRetireUnresolved(t *testing.T) {
	f := newFixture(t)
	g, b, req := issuerRequest(t, f)
	issuedAt := time.Now()
	p, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("small_issue=%s", time.Since(issuedAt))
	keys, err := f.store.ReferenceKeys(t.Context(), "provider")
	if err != nil {
		t.Fatal(err)
	}
	v, err := daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: req.Scope, Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	if err = v.FirstUseAt(time.Unix(0, f.clock.Load()).UTC(), 0); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Fence(t.Context(), g); err == nil {
		t.Fatal("hard retirement overtook unresolved reference")
	}
	var generation string
	if err = f.db.QueryRow(`SELECT generation_counter FROM adhoc_run_epochs WHERE run_id=?`, g.Run.RunID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != g.Run.Lease.Generation {
		t.Fatal("failed fence advanced generation")
	}
	// Receipt acknowledgement is historical and remains valid after soft revoke.
	r, err := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: r})
	if err != nil {
		t.Fatal(err)
	}
	acknowledgedAt := time.Now()
	if err = f.store.ResolveTaskEffect(t.Context(), g, p, raw); err != nil {
		t.Fatal(err)
	}
	t.Logf("small_receipt_acknowledgement=%s", time.Since(acknowledgedAt))
	op, err := adhoclease.EffectJournalOperation(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ReadReceipt(t.Context(), g, op); err != nil {
		t.Fatalf("provider confirmation broke host receipt recovery: %v", err)
	}
	fencedAt := time.Now()
	if err = f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	t.Logf("small_fence=%s", time.Since(fencedAt))
}

func TestAdhocReferenceNoIssueAfterLoss(t *testing.T) {
	for _, scenario := range []string{"revoked", "expired", "stale-generation", "closed-binding"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t)
			g, b, req := issuerRequest(t, f)
			switch scenario {
			case "revoked":
				if err := f.store.RequestRevocation(t.Context(), g); err != nil {
					t.Fatal(err)
				}
			case "stale-generation":
				if _, err := f.db.Exec(`UPDATE adhoc_run_epochs SET generation_counter=generation_counter+1 WHERE run_id=?`, g.Run.RunID); err != nil {
					t.Fatal(err)
				}
			case "closed-binding":
				if _, err := f.db.Exec(`UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=?`, b.ID); err != nil {
					t.Fatal(err)
				}
			default:
				f.clock.Add(int64(2 * time.Second))
			}
			if _, err := f.store.IssueTaskEffect(t.Context(), g, b, req); err == nil {
				t.Fatal("reference issued after lease loss")
			}
		})
	}
}

func TestAdhocReferencePhasePinOrdering(t *testing.T) {
	f := newFixture(t)
	g, b, req := issuerRequest(t, f)
	p, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.CloseTaskIntent(t.Context(), g, b); err != nil {
		t.Fatal(err)
	}
	if err = f.store.HoldTaskBinding(t.Context(), g, b, "safe diagnostic"); err != nil {
		t.Fatal(err)
	}
	var phase string
	if err = f.db.QueryRow(`SELECT phase FROM adhoc_task_bindings WHERE binding_id=?`, b.ID).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != p.Operation.BindingPhase {
		t.Fatal("phase closure overtook issued policy right")
	}
	op := operation(t, "run_state")
	if err = f.store.RecordIntent(t.Context(), g, op, adhoclease.Acquiring); err == nil {
		t.Fatal("stage invalidation admitted while reference pinned")
	}
	if err = f.store.RequestRevocation(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	keys, err := f.store.ReferenceKeys(t.Context(), req.Scope.Audience)
	if err != nil {
		t.Fatal(err)
	}
	v, err := daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: req.Scope, Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	if err = v.FirstUseAt(time.Unix(0, f.clock.Load()).UTC(), 0); err != nil {
		t.Fatal("issued right did not survive soft revoke:", err)
	}
}

func TestAdhocReferenceEpochRetirementRequiresClosedBindings(t *testing.T) {
	f := newFixture(t)
	g, b, req := issuerRequest(t, f)
	p, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal(err)
	}
	r, err := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: r})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.ResolveTaskEffect(t.Context(), g, p, raw); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	// No active grant or unresolved right can mask the independent live guard pin.
	if err = f.store.RotateReferenceIssuer(t.Context()); err == nil {
		t.Fatal("epoch retired with a live reservation")
	}
	keys, err := f.store.ReferenceKeys(t.Context(), req.Scope.Audience)
	if err != nil {
		t.Fatal(err)
	}
	if keys[p.Reference.Claims.KeyID].HistoryOnly {
		t.Fatal("recovery signing epoch retired before guard absence proof")
	}
	req.Kind, req.OperationID = "release", "release-operation"
	q, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal("live reservation stranded during rotation drain:", err)
	}
	if q.Reference.Claims.IssuerEpoch != p.Reference.Claims.IssuerEpoch {
		t.Fatal("release was rebound to a different epoch")
	}
	r, err = daemonproto.NewAdhocEffectReceipt(q, "closed", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: r})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.ResolveTaskEffect(t.Context(), g, q, raw); err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Now()
	if err = f.store.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("small_rotation=%s", time.Since(rotatedAt))
	keys, err = f.store.ReferenceKeys(t.Context(), req.Scope.Audience)
	if err != nil {
		t.Fatal(err)
	}
	if !keys[p.Reference.Claims.KeyID].HistoryOnly {
		t.Fatal("closed epoch did not retire")
	}
	// A still-running provider has only its original pre-spawn key snapshot.
	// Another provider's fresh bootstrap must not authorize this old attachment.
	oldKeys := req.VerificationKeys
	nextGrant := f.grant(t)
	nextBinding, err := f.store.RequestTaskBinding(t.Context(), nextGrant, "provider", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	req.Kind, req.OperationID = "reserve", "next-reserve"
	req.VerificationKeys = oldKeys
	if _, err = f.store.IssueTaskEffect(t.Context(), nextGrant, nextBinding, req); err == nil {
		t.Fatal("new epoch issued to a provider with stale pre-spawn bootstrap")
	}
	req.VerificationKeys = keys
	if _, err = f.store.IssueTaskEffect(t.Context(), nextGrant, nextBinding, req); err != nil {
		t.Fatal("fresh trusted provider bootstrap refused:", err)
	}
}

func TestAdhocReferenceCancellationResolvesSameRight(t *testing.T) {
	f := newFixture(t)
	g, b, req := issuerRequest(t, f)
	p, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal(err)
	}
	control, err := f.store.CancelTaskEffect(t.Context(), g, p)
	if err != nil {
		t.Fatal(err)
	}
	tombstone, err := daemonproto.NewAdhocCancellationTombstone(control, time.Unix(0, f.clock.Load()).UTC())
	if err != nil {
		t.Fatal(err)
	}
	nested, err := json.Marshal(tombstone)
	if err != nil {
		t.Fatal(err)
	}
	c := control.Claims
	raw, err := json.Marshal(daemonproto.AdhocCancelResult{Version: 2, Receipt: daemonproto.AdhocCancelReceipt{Version: 1, IssuerID: c.IssuerID, ReferenceID: c.ReferenceID, ReferenceClaimsDigest: c.ReferenceClaimsDigest, OperationID: c.OperationID, RequestDigest: c.RequestDigest, CancellationID: c.CancellationID, Outcome: "cancelled", Receipt: nested}})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.ResolveTaskCancellation(t.Context(), g, p, control, raw); err != nil {
		t.Fatal(err)
	}
	if err = f.store.RotateReferenceIssuer(t.Context()); err == nil {
		t.Fatal("active grant lost its issuer epoch after a cancelled reserve")
	}
	if err = f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if err = f.store.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal("cancelled reserve left a phantom guard:", err)
	}
}

func TestAdhocReferenceStoreCloseIsIdempotent(t *testing.T) {
	f := newFixture(t)
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal("host restart cleanup failed:", err)
	}
}

func TestAdhocReferenceRenewalDoesNotReadWitness(t *testing.T) {
	f := newUnopenedFixture(t)
	f.config.IssuerDirectory = filepath.Join(t.TempDir(), "issuer")
	var err error
	f.store, err = adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	g := f.grant(t)
	path := filepath.Join(f.config.IssuerDirectory, "witness.json")
	if err = os.Rename(path, path+".unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Renew(t.Context(), g); err != nil {
		t.Fatal("healthy renewal consulted the witness filesystem", err)
	}
	if err = f.store.Fence(t.Context(), g); err == nil {
		t.Fatal("authority boundary ignored missing witness")
	}
	if _, err = f.store.Renew(t.Context(), g); err == nil {
		t.Fatal("renewal ignored the continuity quarantine latch")
	}
}

func TestAdhocReferenceEpochRequiresGuardAbsenceProof(t *testing.T) {
	f := newFixture(t)
	g, b, req := issuerRequest(t, f)
	p, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal(err)
	}
	r, err := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: r})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.ResolveTaskEffect(t.Context(), g, p, raw); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	// A local phase is not the provider's exact guard-absence proof. Isolate this
	// predicate with no active grant, unresolved right or nonclosed host binding.
	if _, err = f.db.Exec(`UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if err = f.store.RotateReferenceIssuer(t.Context()); err == nil {
		t.Fatal("epoch retired without exact provider guard absence")
	}
	keys, err := f.store.ReferenceKeys(t.Context(), req.Scope.Audience)
	if err != nil {
		t.Fatal(err)
	}
	if keys[p.Reference.Claims.KeyID].HistoryOnly {
		t.Fatal("live provider guard lost its signing epoch")
	}
}

func TestAdhocReferenceFreshIssuanceSkewBounds(t *testing.T) {
	f := newFixture(t)
	g, b, req := issuerRequest(t, f)
	bootstrap, err := f.store.ReferenceBootstrap(t.Context(), req.Scope.Audience)
	if err != nil {
		t.Fatal(err)
	}
	skew := time.Duration(bootstrap.ClockSkewNS)
	if skew <= 0 {
		t.Fatal("fresh issuance must support nonzero clock uncertainty")
	}
	p, err := f.store.IssueTaskEffect(t.Context(), g, b, req)
	if err != nil {
		t.Fatal(err)
	}
	trust := daemonproto.AdhocEffectTrust{Scope: req.Scope, Keys: bootstrap.Keys}
	effect, err := daemonproto.AuthenticateAdhocEffectReference(p, trust)
	if err != nil {
		t.Fatal(err)
	}
	control, err := f.store.CancelTaskEffect(t.Context(), g, p)
	if err != nil {
		t.Fatal(err)
	}
	cancellation, err := daemonproto.AuthenticateAdhocCancellation(control, trust)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		issuedAt time.Time
		firstUse func(time.Time, time.Duration) error
	}{
		{"effect", p.Reference.Claims.IssuedAt, effect.FirstUseAt},
		{"cancellation", control.Claims.IssuedAt, cancellation.FirstUseAt},
	} {
		for _, offset := range []time.Duration{-skew, 0, skew} {
			t.Run(tc.name+"/"+offset.String(), func(t *testing.T) {
				if err := tc.firstUse(tc.issuedAt.Add(offset), skew); err != nil {
					t.Fatalf("fresh published right refused within trusted skew bound: %v", err)
				}
			})
		}
	}
}
