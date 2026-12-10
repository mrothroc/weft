package sqlite

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/model"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type decisionConsumers interface {
	escalation.EscalationProvider
	escalation.PendingCountProvider
	GetEscalation(context.Context, string) (*escalation.Escalation, error)
	InsertEscalation(context.Context, *escalation.Escalation) (*escalation.Escalation, error)
	UpdateEscalation(context.Context, *escalation.Escalation) (*escalation.Escalation, error)
	DeleteEscalation(context.Context, string) error
	ListAllEscalationsLimited(context.Context, int) ([]*escalation.Escalation, error)
}

func TestDecisionConsumersWithoutLegacyTables(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unclaimed", true: "claimed"}[claimed], func(t *testing.T) {
			s, native, p := decisionContextFixture(t)
			s.DB().SetMaxOpenConns(1)
			if _, err := s.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
				t.Fatal(err)
			}
			// The provider database has never contained the other owner's legacy table.
			c, ok := any(native).(decisionConsumers)
			if !ok {
				t.Fatal("native owner has no write-capable consumer adapter")
			}
			original, err := c.GetEscalation(t.Context(), "native-question")
			if err != nil {
				t.Fatal(err)
			}
			if claimed {
				snapshot, e := native.Context(t.Context(), p)
				if e != nil {
					t.Fatal(e)
				}
				if _, e = native.ReserveDispatchSession(t.Context(), decisionReserve(t, s, snapshot)); e != nil {
					t.Fatal(e)
				}
			}
			changed := *original
			changed.Question = "changed question"
			imported := *original
			imported.ID = "imported-question"
			for _, op := range []struct {
				name string
				call func() error
			}{
				{"resolve", func() error {
					_, e := c.ResolveEscalation(t.Context(), original.ID, "first answer", "operator")
					return e
				}},
				{"update", func() error { _, e := c.UpdateEscalation(t.Context(), &changed); return e }},
				{"import", func() error { _, e := c.InsertEscalation(t.Context(), &imported); return e }},
				{"delete", func() error { return c.DeleteEscalation(t.Context(), original.ID) }},
			} {
				t.Run(op.name, func(t *testing.T) {
					err := op.call()
					if claimed {
						if err == nil {
							t.Fatal("competing writer succeeded")
						}
					} else if err != nil {
						t.Fatal(err)
					}
				})
			}
			if claimed {
				after, e := c.GetEscalation(t.Context(), original.ID)
				if e != nil || !reflect.DeepEqual(original, after) {
					t.Fatal("refusal changed decision", after, e)
				}
			} else {
				if _, e := c.GetEscalation(t.Context(), original.ID); !errors.Is(e, escalation.ErrNotFound) {
					t.Fatal("delete did not remove decision", e)
				}
				if e := c.DeleteEscalation(t.Context(), "missing"); e != nil {
					t.Fatal(e)
				}
				// Identity and used revisions survive deletion.
				if _, e := c.InsertEscalation(t.Context(), original); e == nil {
					t.Fatal("deleted identity reused")
				}
			}
			if _, e := c.CountPendingEscalations(t.Context()); e != nil {
				t.Fatal(e)
			}
			if _, e := c.ListAllEscalationsLimited(t.Context(), 100); e != nil {
				t.Fatal(e)
			}
			if e := native.WithTx(t.Context(), func(tx storage.Store) error {
				if _, ok := tx.(interface {
					InsertEscalation(context.Context, *escalation.Escalation) (*escalation.Escalation, error)
				}); !ok {
					t.Fatal("import cannot join provider transaction")
				}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestDecisionConsumerOmittedCollections(t *testing.T) {
	_, native, _ := decisionContextFixture(t)
	e, err := native.GetEscalation(t.Context(), "native-question")
	if err != nil {
		t.Fatal(err)
	}
	e.ID = "omitted-collections"
	e.Options = nil
	e.Metadata = nil
	imported, err := native.InsertEscalation(t.Context(), e)
	if err != nil {
		t.Fatal("optional import fields refused", err)
	}
	if imported.Options == nil || imported.Metadata == nil {
		t.Fatal("owner view is not canonical")
	}
	imported.Options = nil
	imported.Metadata = nil
	if _, err = native.UpdateEscalation(t.Context(), imported); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionConsumerSerializesBeforeReadingClaims(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	_, native, params := seedDecisionContext(t, s)
	if _, err := s.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
		t.Fatal(err)
	}
	view, err := native.Context(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	request := decisionReserve(t, s, view)
	other, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err = other.DB().Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	trace.Reset(func(ctx context.Context, q string) error {
		if strings.HasPrefix(q, "select record from task_decisions") {
			once.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
			return ctx.Err()
		}
		return nil
	})
	done := make(chan error, 1)
	go func() { _, err := native.ResolveEscalation(ctx, "native-question", "answer", "operator"); done <- err }()
	released, joined := false, false
	defer func() {
		cancel()
		if !released {
			close(release)
		}
		if !joined {
			<-done
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("consumer did not reach read barrier")
	}
	if _, err = other.DecisionContextStore().ReserveDispatchSession(t.Context(), request); err == nil {
		t.Error("reservation crossed the consumer writer before claim validation")
	}
	close(release)
	released = true
	select {
	case err = <-done:
		joined = true
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("consumer did not finish")
	}
	if _, err = other.DecisionContextStore().ReserveDispatchSession(t.Context(), request); !errors.Is(err, model.ErrConflict) {
		t.Fatal("stale reservation did not receive context refusal", err)
	}
}

func TestDecisionConsumerImportTimestampOffsets(t *testing.T) {
	_, native, _ := decisionContextFixture(t)
	e, err := native.GetEscalation(t.Context(), "native-question")
	if err != nil {
		t.Fatal(err)
	}
	e.ID = "offset-question"
	e.CreatedAt = e.CreatedAt.In(time.FixedZone("source-offset", 60*60))
	resolved := e.CreatedAt.Add(time.Hour)
	e.ResolvedAt = &resolved
	imported, err := native.InsertEscalation(t.Context(), e)
	if err != nil {
		t.Fatal("valid import timestamp refused", err)
	}
	if !imported.CreatedAt.Equal(e.CreatedAt) || !imported.ResolvedAt.Equal(*e.ResolvedAt) || imported.CreatedAt.Location() != time.UTC || imported.ResolvedAt.Location() != time.UTC {
		t.Fatal("timestamp instants changed", imported)
	}
	imported.ResolvedAt = &resolved
	updated, err := native.UpdateEscalation(t.Context(), imported)
	if err != nil || !updated.ResolvedAt.Equal(resolved) || updated.ResolvedAt.Location() != time.UTC {
		t.Fatal("edit timestamp changed", updated, err)
	}
}
