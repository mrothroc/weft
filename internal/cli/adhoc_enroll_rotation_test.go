//go:build unix

package cli

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func enrollmentGrant(t *testing.T, f enrollmentFixture, s *adhoclease.Store, key, task string) adhoclease.Grant {
	t.Helper()
	journal := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: key, Digest: "fixture", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return key })
	if err != nil {
		t.Fatal(err)
	}
	run, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.Acquire(t.Context(), adhoclease.GrantRequest{Admission: run, SourceRoot: f.root, TaskRef: task, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return grant
}
func TestAdhocEnrollRotateDrainPersists(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	first := f.enroll(t)
	s, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	grant := enrollmentGrant(t, enrollmentFixture{f.root}, s, "live-run", "")
	out, diag, err := f.invoke(t, "--rotate")
	enrollmentKind(t, out, diag, err, "adhoc_reference_recovery_required")
	if _, err = s.Renew(t.Context(), grant); err != nil {
		t.Fatal("drain stranded the valid old run", err)
	}
	journal := admissionstore.New(cfg.Path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "new-run", Digest: "fixture", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return "new-run" })
	if err != nil {
		t.Fatal(err)
	}
	run, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Acquire(t.Context(), adhoclease.GrantRequest{Admission: run, SourceRoot: f.root, TTL: time.Minute, Cadence: time.Second}); err == nil {
		t.Fatal("durable drain admitted a new grant")
	}
	if f.enroll(t) != first {
		t.Fatal("plain enrollment advanced or cleared drain")
	}
	if err = s.Fence(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	next := f.enroll(t, "--rotate")
	if next.IssuerEpoch == first.IssuerEpoch {
		t.Fatal("lawful drain did not permit rotation")
	}
}
func TestAdhocEnrollRotateIndependentBlockers(t *testing.T) {
	base := captureFixtureInputs()
	cliartifact.ParallelProcessParent(t)
	base = enrollmentInputsWithDriver(t, base)
	for _, block := range []string{"binding", "closed_without_guard", "unresolved"} {
		t.Run(block, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newEnrollmentFixtureExplicit(t, base)
			cfg := f.seed(t)
			first := f.enroll(t)
			s, err := adhoclease.Open(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			g := enrollmentGrant(t, enrollmentFixture{f.root}, s, "task-run", "subject")
			binding, err := s.RequestTaskBinding(t.Context(), g, "provider", "store", "actor")
			if err != nil {
				t.Fatal(err)
			}
			keys, err := s.ReferenceKeys(t.Context(), "provider")
			if err != nil {
				t.Fatal(err)
			}
			req := adhoclease.TaskEffectRequest{VerificationKeys: keys, Scope: daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: "subject", TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: g.SourceRoot}, OperationID: "reserve-operation", Kind: "reserve", Command: json.RawMessage(`{}`)}
			issued, err := s.IssueTaskEffect(t.Context(), g, binding, req)
			if err != nil {
				t.Fatal(err)
			}
			resolve := func(p daemonproto.AdhocEffectParams, phase string) {
				receipt, e := daemonproto.NewAdhocEffectReceipt(p, phase, "")
				if e != nil {
					t.Fatal(e)
				}
				raw, e := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
				if e != nil {
					t.Fatal(e)
				}
				if e = s.ResolveTaskEffect(t.Context(), g, p, raw); e != nil {
					t.Fatal(e)
				}
			}
			resolve(issued, "reserved")
			if err = s.Fence(t.Context(), g); err != nil {
				t.Fatal(err)
			}
			if block == "unresolved" {
				req.Kind, req.OperationID = "release", "release-operation"
				release, e := s.IssueTaskEffect(t.Context(), g, binding, req)
				if e != nil {
					t.Fatal(e)
				}
				resolve(release, "closed")
			}
			if block != "binding" {
				// Isolate a single SQL predicate with otherwise valid retained owner rows.
				db, e := sql.Open("sqlite", cfg.Path)
				if e != nil {
					t.Fatal(e)
				}
				q := `UPDATE adhoc_task_bindings SET phase='closed'`
				if block == "unresolved" {
					q = `UPDATE adhoc_issued_references SET outcome=NULL,outcome_kind=NULL WHERE operation_id='release-operation'`
				}
				_, e = db.Exec(q)
				ce := db.Close()
				if e != nil || ce != nil {
					t.Fatalf("isolated blocker fixture: %v %v", e, ce)
				}
			}
			out, diag, err := f.invoke(t, "--rotate")
			enrollmentKind(t, out, diag, err, "adhoc_reference_recovery_required")
			if f.enroll(t) != first {
				t.Fatal("blocked epoch was retired")
			}
			if block == "binding" {
				req.Kind, req.OperationID = "release", "release-operation"
				release, e := s.IssueTaskEffect(t.Context(), g, binding, req)
				if e != nil {
					t.Fatal("old-epoch recovery release stranded", e)
				}
				if release.Reference.Claims.IssuerEpoch != first.IssuerEpoch {
					t.Fatal("recovery release rebound to new epoch")
				}
				resolve(release, "closed")
				if next := f.enroll(t, "--rotate"); next.IssuerEpoch == first.IssuerEpoch {
					t.Fatal("exact guard absence did not permit rotation")
				}
			}
		})
	}
}
