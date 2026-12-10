package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestAdhocReferenceProviderWithoutHostStorage(t *testing.T) {
	conformancetest.RunAdhocEffects(t, func(t *testing.T, i *conformancetest.AdhocIssuer) conformancetest.AdhocFixture {
		f, _ := nativeAdhocFixture(t, i)
		return f
	})
}

func nativeAdhocFixture(t *testing.T, i *conformancetest.AdhocIssuer) (conformancetest.AdhocFixture, *service.AdhocTaskCoordinator) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	s, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "reference fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "reference fixture"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := sqlite.AdhocStoreID(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	attachment := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: id, ProviderPartition: "partition", SourceRoot: root}
	var scope daemonproto.AdhocEffectScope
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		scope, e = sqlite.AdhocTaskScope(t.Context(), tx, attachment, task.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	coord := service.AdhocTaskCoordinator{Store: s, Root: root, StoreID: id, Attachment: attachment, Bootstrap: daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "provider", Keys: i.Keys("provider")}, Now: func() time.Time { return i.Now }, TaskService: func(tx storage.Store) *service.TaskService {
		return service.NewTaskService(service.DepsFromFullStore(tx))
	}}
	return conformancetest.AdhocFixture{Scope: scope, SetKeys: func(keys map[string]daemonproto.AdhocVerificationKey) { coord.Bootstrap.Keys = keys }, Invoke: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocContract {
			if _, e := daemonproto.DecodeAdhocContractParams(raw); e != nil {
				return nil, e
			}
			return json.Marshal(daemonproto.NewAdhocContractResult(attachment, strings.Repeat("A", 43)))
		}
		if method == daemonproto.MethodTaskAdhocScope {
			q, e := daemonproto.DecodeAdhocScopeParams(raw)
			if e != nil {
				return nil, e
			}
			if q.ExpectedScope != attachment || q.TaskRef != task.ID {
				return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
			}
			return json.Marshal(daemonproto.AdhocScopeResult{Version: 2, AdhocEffectScope: scope})
		}
		if method == daemonproto.MethodTaskAdhocCancel {
			p, e := daemonproto.DecodeAdhocCancelParams(raw)
			if e != nil {
				return nil, e
			}
			r, e := coord.Cancel(ctx, p)
			if e != nil {
				return nil, e
			}
			return json.Marshal(r)
		}
		p, e := daemonproto.DecodeAdhocEffectRequest(method, raw)
		if e != nil {
			return nil, e
		}
		var r daemonproto.AdhocEffectResult
		if method == daemonproto.MethodTaskAdhocInspect {
			r, e = coord.Inspect(ctx, p)
		} else {
			r, e = coord.Apply(ctx, p)
		}
		if e != nil {
			return nil, e
		}
		return json.Marshal(r)
	}, Observe: func() conformancetest.AdhocObservation {
		return sqlitetest.ObserveAdhoc(t, s.(*sqlite.SQLiteStore).DB(), task.ID)
	}, Restart: func() {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = storeinit.OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		coord.Store = s
	}, HostResourcesAbsent: func() bool { _, e := os.Stat(filepath.Join(root, "daemon.db")); return os.IsNotExist(e) }}, &coord

}

// retryAdhocStore aborts the first real native transaction after its callback,
// then reruns the same callback with an advanced verifier clock.
type retryAdhocStore struct {
	storage.Store
	between func()
	aborted bool
}

func (s *retryAdhocStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	abort := errors.New("deliberate transaction retry")
	err := s.Store.WithTx(ctx, func(tx storage.Store) error {
		if e := fn(tx); e != nil {
			return e
		}
		s.aborted = true
		return abort
	})
	if !errors.Is(err, abort) {
		return err
	}
	s.between()
	return s.Store.WithTx(ctx, fn)
}
func TestAdhocReferenceRetryRechecksSkewBounds(t *testing.T) {
	for _, kind := range []string{"effect", "cancellation"} {
		t.Run(kind, func(t *testing.T) {
			i := conformancetest.NewAdhocIssuer(t)
			f, c := nativeAdhocFixture(t, i)
			invoke := func(method string, p any) error {
				raw, e := json.Marshal(p)
				if e != nil {
					t.Fatal(e)
				}
				_, e = f.Invoke(t.Context(), method, raw)
				return e
			}
			if err := invoke(daemonproto.MethodTaskAdhocReserve, i.Sign(t, i.Operation(f.Scope, "reserve", "reserve"))); err != nil {
				t.Fatal(err)
			}
			if err := invoke(daemonproto.MethodTaskAdhocApply, i.Sign(t, i.Operation(f.Scope, "activate", "activate"))); err != nil {
				t.Fatal(err)
			}
			p := i.Sign(t, i.Operation(f.Scope, "progress", "retry-progress"))
			control := i.Cancel(t, p)
			until := p.Reference.Claims.AdmitUntil
			if kind == "cancellation" {
				until = control.Claims.AdmitUntil
			}
			now := until.Add(-2 * time.Millisecond)
			c.Now = func() time.Time { return now }
			c.Bootstrap.ClockSkewNS = int64(time.Millisecond)
			retry := &retryAdhocStore{Store: c.Store, between: func() { now = until.Add(-time.Millisecond / 2) }}
			c.Store = retry
			before := f.Observe()
			var err error
			if kind == "effect" {
				err = invoke(daemonproto.MethodTaskAdhocApply, p)
			} else {
				err = invoke(daemonproto.MethodTaskAdhocCancel, control)
			}
			var pe *transport.ProtocolError
			if !retry.aborted || !errors.As(err, &pe) || pe.ErrorKind() != "adhoc_reference_expired" {
				t.Fatalf("retry did not recompute skew interval: aborted=%v err=%v", retry.aborted, err)
			}
			if got := f.Observe(); got != before {
				t.Fatalf("aborted attempt escaped native transaction: before=%+v after=%+v", before, got)
			}
		})
	}
}

func TestAdhocReferenceReceiptSurvivesDeleteAndRelease(t *testing.T) {
	i := conformancetest.NewAdhocIssuer(t)
	f, c := nativeAdhocFixture(t, i)
	apply := func(method string, p daemonproto.AdhocEffectParams) daemonproto.AdhocEffectResult {
		t.Helper()
		raw, _ := json.Marshal(p)
		response, err := f.Invoke(t.Context(), method, raw)
		if err != nil {
			t.Fatal(err)
		}
		r, err := daemonproto.DecodeAdhocEffectResult(response, p)
		if err != nil || r.Receipt.Phase == "refused" {
			t.Fatalf("positive receipt: %+v %v", r, err)
		}
		return r
	}
	reserve := i.Sign(t, i.Operation(f.Scope, "reserve", "reserve"))
	original := apply(daemonproto.MethodTaskAdhocReserve, reserve)
	apply(daemonproto.MethodTaskAdhocApply, i.Sign(t, i.Operation(f.Scope, "activate", "activate")))
	apply(daemonproto.MethodTaskAdhocRelease, i.Sign(t, i.Operation(f.Scope, "release", "release")))
	if _, err := c.Store.(*sqlite.SQLiteStore).DB().Exec(`DELETE FROM tasks WHERE id=?`, f.Scope.TaskRef); err != nil {
		t.Fatal(err)
	}
	f.Restart()
	i.Now = reserve.Reference.Claims.AdmitUntil.Add(time.Hour)
	for _, method := range []string{daemonproto.MethodTaskAdhocReserve, daemonproto.MethodTaskAdhocInspect} {
		r := apply(method, reserve)
		if !r.Historical || !reflect.DeepEqual(r.Receipt, original.Receipt) {
			t.Fatal("task deletion erased historical receipt")
		}
	}
	if f.Observe().Slots != 3 {
		t.Fatal("release/deletion pruned receipt ledger")
	}
}
