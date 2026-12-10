package sqlite

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestAdhocReferenceHistoricalReceipt(t *testing.T) {
	s, prior, _ := adhocGuardHelperFixture(t)
	issuer := conformancetest.NewAdhocIssuer(t)
	id, err := AdhocStoreID(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	attachment := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: id, ProviderPartition: "partition", SourceRoot: prior.Intent.Authority.SourceRoot}
	err = s.WithTx(t.Context(), func(tx storage.Store) error {
		scope, e := AdhocTaskScope(t.Context(), tx, attachment, prior.Intent.Authority.TaskRef)
		if e != nil {
			return e
		}
		p := issuer.Sign(t, issuer.Operation(scope, "reserve", "operation"))
		r, e := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
		if e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, p, r, issuer.Now); e != nil {
			return e
		}
		got, e := ReadAdhocEffectReceipt(t.Context(), tx, p)
		if e != nil {
			return e
		}
		if !got.Historical {
			t.Fatal("exact readback is not historical")
		}
		a, _ := json.Marshal(r)
		b, _ := json.Marshal(got.Receipt)
		if string(a) != string(b) {
			t.Fatal("historical receipt changed")
		}
		changed := issuer.Sign(t, issuer.Operation(scope, "reserve", "other-operation"))
		changed.Reference = p.Reference
		if _, e = ReadAdhocEffectReceipt(t.Context(), tx, changed); e == nil {
			t.Fatal("conflicting reuse returned original receipt")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdhocReferenceUniqueSlots(t *testing.T) {
	s, prior, _ := adhocGuardHelperFixture(t)
	i := conformancetest.NewAdhocIssuer(t)
	err := s.WithTx(t.Context(), func(tx storage.Store) error {
		id, e := AdhocStoreID(t.Context(), tx)
		if e != nil {
			return e
		}
		scope, e := AdhocTaskScope(t.Context(), tx, daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: id, ProviderPartition: "partition", SourceRoot: prior.Intent.Authority.SourceRoot}, prior.Intent.Authority.TaskRef)
		if e != nil {
			return e
		}
		p := i.Sign(t, i.Operation(scope, "progress", "progress-one"))
		r, e := daemonproto.NewAdhocEffectReceipt(p, "active", "")
		if e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, p, r, i.Now); e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, p, r, i.Now); e == nil {
			t.Fatal("duplicate reference slot committed")
		}
		other := i.Sign(t, p.Operation)
		otherReceipt, e := daemonproto.NewAdhocEffectReceipt(other, "active", "")
		if e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, other, otherReceipt, i.Now); e == nil {
			t.Fatal("another reference repeated the same operation")
		}
		conflict := p
		conflict.Operation.OperationID = "conflicting-reference-operation"
		conflict = i.Resign(t, conflict)
		conflictReceipt, e := daemonproto.NewAdhocEffectReceipt(conflict, "active", "")
		if e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, conflict, conflictReceipt, i.Now); e == nil {
			t.Fatal("same reference occupied two operations")
		}
		terminal := p.Operation
		terminal.Kind = "complete"
		terminal.Mode = "settling"
		terminal.OperationID = "terminal-one"
		firstTerminal := i.Sign(t, terminal)
		terminalReceipt, e := daemonproto.NewAdhocEffectReceipt(firstTerminal, "closing", "")
		if e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, firstTerminal, terminalReceipt, i.Now); e != nil {
			return e
		}
		op := terminal
		op.OperationID = "terminal-two"
		competing := i.Sign(t, op)
		competingReceipt, e := daemonproto.NewAdhocEffectReceipt(competing, "closing", "")
		if e != nil {
			return e
		}
		if e = PutAdhocEffectReceipt(t.Context(), tx, competing, competingReceipt, i.Now); e == nil {
			t.Fatal("competing successful terminal occupied the same binding")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdhocReferenceFrozenHistoricalDDLAtHistoricalStep(t *testing.T) {
	open := func(name string) *sql.DB {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "historical.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		if _, err = db.Exec(string(raw)); err != nil {
			t.Fatal(err)
		}
		return db
	}
	before := open("schema_v59.sql")
	captured := open("schema_v61.sql")
	tx, err := before.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateV59ToV60(tx); err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			t.Error(rollbackErr)
		}
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"adhoc_task_guards", "adhoc_task_receipts"} {
		assertColumnTuplesMatch(t, table, pragmaTableColumns(t, captured, table), pragmaTableColumns(t, before, table))
	}
}

func TestAdhocReferenceTaskIncarnationSurvivesRecreation(t *testing.T) {
	s, prior, _ := adhocGuardHelperFixture(t)
	attachment := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: prior.Intent.Authority.SourceRoot}
	id := prior.Intent.Authority.TaskRef
	var before, after daemonproto.AdhocEffectScope
	if err := s.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		before, e = AdhocTaskScope(t.Context(), tx, attachment, id)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	// Capture all named task columns through the existing PRAGMA preservation
	// helper; importing/recreating the same ID must fire the creation trigger.
	columns := pragmaTableColumns(t, s.DB(), "tasks")
	names := make([]string, len(columns))
	for n, c := range columns {
		names[n] = c.name
	}
	list := strings.Join(names, ",")
	if _, err := s.DB().Exec(`CREATE TEMP TABLE retained_task AS SELECT `+list+` FROM tasks WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`DELETE FROM tasks WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO tasks(` + list + `) SELECT ` + list + ` FROM retained_task`); err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		after, e = AdhocTaskScope(t.Context(), tx, attachment, id)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if before.TaskLifetime == after.TaskLifetime || before.TaskGeneration == after.TaskGeneration {
		t.Fatal("recreated task reused its old lifetime/generation")
	}
	if err := s.WithTx(t.Context(), func(tx storage.Store) error { return CheckAdhocTaskScope(t.Context(), tx, before) }); err == nil {
		t.Fatal("obsolete task lifetime accepted after same-ID recreation")
	}
}
