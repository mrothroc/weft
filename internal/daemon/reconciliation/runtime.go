// Package reconciliation combines authorized observations with source-side evidence.
package reconciliation

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sort"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type Source struct {
	Root   string
	Inputs runtimepath.Inputs
	Now    func() time.Time
}

func (s Source) JournalPath() string {
	return filepath.Join(s.Root, storepaths.DirName, storepaths.DaemonDBFileName)
}

const unknown = "runtime_unavailable"

var descriptions = map[string]string{
	unknown:                "Cannot verify runtime evidence. Check provider support and retry.",
	"run_missing":          "Expected run is absent from its authoritative index",
	"run_parked":           "Continuation awaits a decision or authorized resumption",
	"terminal_unconfirmed": "Prepared terminal report still awaits settlement",
	"lease_missing":        "Expected acquisition has no grant",
	"lease_fenced":         "Acquisition has lost its generation",
	"lease_expired":        "Grant has reached its expiry",
}

func finding(v daemonproto.RunExpectation, reason string) reconcile.Item {
	i := reconcile.Item{Source: "run", Kind: "gap", RunID: v.RunID, Reason: reason, Diagnostic: descriptions[reason]}
	if reason == unknown {
		i.Kind = "not_evaluated"
	} else if advice := v.Remedies[reason]; advice.Valid() {
		i.Remedy = advice
	}
	return i
}

func (s Source) inspect(ctx context.Context, r daemonproto.ReconcileRuntimeResult) []reconcile.Item {
	var items []reconcile.Item
	for _, v := range r.Runs {
		if ctx.Err() != nil {
			break
		}
		if reason := s.observe(ctx, r, v); reason != "" {
			items = append(items, finding(v, reason))
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].RunID == items[j].RunID {
			return items[i].Reason < items[j].Reason
		}
		return items[i].RunID < items[j].RunID
	})
	return items
}

func (s Source) observe(ctx context.Context, r daemonproto.ReconcileRuntimeResult, v daemonproto.RunExpectation) string {
	if !v.Consistent() {
		return unknown
	}
	switch v.Phase {
	case "queued", "undispatched", "consumed", "superseded", "terminal", "released":
		return ""
	case "missing":
		return "run_missing"
	}
	var reason string
	scope := executor.ScopeTask{ScopeID: s.Root, Subject: executor.RunStateSubject{Owner: r.Owner, Store: r.Store, TaskRef: r.Subject}}
	err := s.snapshot(ctx, v, func(ctx context.Context, tx *sql.Tx, issuer *adhoclease.ExistingIssuer) error {
		reason = s.classify(ctx, tx, issuer, scope, v)
		return nil
	})
	if err != nil {
		return unknown
	}
	return reason
}

func (s Source) snapshot(ctx context.Context, v daemonproto.RunExpectation, read func(context.Context, *sql.Tx, *adhoclease.ExistingIssuer) error) (err error) {
	if v.Placement == "adhoc" && (v.Phase == "in_flight" || v.Phase == "settling") {
		issuer, e := dispatch.OpenExistingIssuer(ctx, s.Root, s.Inputs)
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, issuer.Close()) }()
		return issuer.InspectRun(ctx, func(ctx context.Context, tx *sql.Tx) error { return read(ctx, tx, issuer) })
	}
	db, err := sql.Open("sqlite", sqliteuri.File(s.JournalPath(), "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return read(ctx, tx, nil)
}

func (s Source) classify(ctx context.Context, tx *sql.Tx, issuer *adhoclease.ExistingIssuer, scope executor.ScopeTask, v daemonproto.RunExpectation) string {
	r, found, err := admissionstore.InspectRun(ctx, tx, v.RunID)
	if err != nil {
		return unknown
	}
	if !found {
		if v.Authority == "journal" && v.Phase == "expected" {
			return "run_missing"
		}
		return unknown
	}
	digest, err := dispatch.CheckObservedRun(r, scope.Subject.TaskRef, v)
	if err != nil {
		return unknown
	}
	if v.Phase == "expected" {
		return ""
	}
	if p := v.Park; p != nil && (p.Owner != scope.Subject.Owner || p.Store != scope.Subject.Store || p.TaskID != scope.Subject.TaskRef) {
		return unknown
	}
	var visit executor.RunStateVisit
	switch executor.ExecutionMode(v.Mode) {
	case executor.ExecutionStaged:
		visit, err = runstate.ObserveVisit(ctx, tx, scope, digest, v)
		if err != nil {
			return unknown
		}
	case executor.ExecutionLegacy:
	default:
		return unknown
	}
	if v.Phase == "parked" {
		return "run_parked"
	}
	lease := v.PoolLease
	if issuer != nil {
		lease, err = issuer.ObserveGrant(ctx, tx, scope, v, visit, s.Now().UTC())
		if err != nil {
			return unknown
		}
	}
	if v.Phase == "settling" && v.Settlement == "outstanding" {
		if visit.Termination == nil || issuer != nil && lease != "outstanding" {
			return unknown
		}
		return "terminal_unconfirmed"
	}
	if lease == "released" || v.Settlement == "confirmed" {
		return ""
	}
	if visit.Termination != nil {
		return unknown
	}
	switch lease {
	case "missing", "expired", "fenced":
		return "lease_" + lease
	case "live":
		return ""
	}
	return unknown
}
