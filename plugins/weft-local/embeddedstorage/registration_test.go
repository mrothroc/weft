package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type pairSet map[[2]string]bool

func dispatcherPairs(d *storageDispatcher) pairSet {
	pairs := make(pairSet, len(d.handlers))
	for key := range d.handlers {
		pairs[[2]string{key.method, key.entity}] = true
	}
	return pairs
}

func allStorageMethodPairs() pairSet {
	pairs := make(pairSet, len(AllStorageMethods()))
	for _, pair := range AllStorageMethods() {
		pairs[pair] = true
	}
	return pairs
}

func assertPairSetsEqual(t *testing.T, wantLabel string, want pairSet, gotLabel string, got pairSet) {
	t.Helper()

	var missing []string
	for pair := range want {
		if !got[pair] {
			missing = append(missing, pair[0]+"/"+pair[1])
		}
	}
	sort.Strings(missing)

	var extra []string
	for pair := range got {
		if !want[pair] {
			extra = append(extra, pair[0]+"/"+pair[1])
		}
	}
	sort.Strings(extra)

	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s and %s differ: missing from %s=%v extra in %s=%v", wantLabel, gotLabel, gotLabel, missing, gotLabel, extra)
	}
}

func TestAllStorageMethodsMatchesDispatcher(t *testing.T) {
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, nil)

	assertPairSetsEqual(t, "dispatcher", dispatcherPairs(d), "AllStorageMethods", allStorageMethodPairs())
}

func TestAllStorageMethodsIncludesDivergentPairs(t *testing.T) {
	pairs := allStorageMethodPairs()
	for _, pair := range [][2]string{
		{"claim", "tasks"},
		{"increment_tasks_completed", "agents"},
	} {
		if !pairs[pair] {
			t.Errorf("AllStorageMethods missing %s/%s", pair[0], pair[1])
		}
	}
}

type recordingRegistrar struct {
	methods map[string]bool
}

func (r *recordingRegistrar) RegisterHandler(component, method string, fn HandlerFunc) error {
	if r.methods == nil {
		r.methods = make(map[string]bool)
	}
	r.methods[component+"/"+method] = true
	return nil
}

func expectedStorageRegistrations() map[string]bool {
	methods := make(map[string]bool)
	for _, pair := range AllStorageMethods() {
		methods["storage/"+pair[0]] = true
	}
	// The neutral readiness method is registered alongside the (method, entity)
	// dispatcher handlers but is intentionally NOT part of AllStorageMethods()
	// (it names no entity). Both the eager and lazy registration paths register
	// it, so the expected set includes it.
	methods["storage/"+StorageMethodPing] = true
	return methods
}

func assertStringSetsEqual(t *testing.T, wantLabel string, want map[string]bool, gotLabel string, got map[string]bool) {
	t.Helper()

	var missing []string
	for method := range want {
		if !got[method] {
			missing = append(missing, method)
		}
	}
	sort.Strings(missing)

	var extra []string
	for method := range got {
		if !want[method] {
			extra = append(extra, method)
		}
	}
	sort.Strings(extra)

	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s and %s differ: missing from %s=%v extra in %s=%v", wantLabel, gotLabel, gotLabel, missing, gotLabel, extra)
	}
}

func TestEagerLazyRegistrationParity(t *testing.T) {
	eagerRoot := t.TempDir()
	store, err := sqlite.New(filepath.Join(eagerRoot, "test.db"), eagerRoot, false)
	if err != nil {
		t.Fatalf("sqlite.New eager store: %v", err)
	}
	defer func() { _ = store.Close() }()

	rec1 := &recordingRegistrar{}
	if err := RegisterBuiltinStorageOnRegistrar(rec1, store); err != nil {
		t.Fatalf("RegisterBuiltinStorageOnRegistrar: %v", err)
	}

	lazyRoot := t.TempDir()
	rec2 := &recordingRegistrar{}
	if _, err := RegisterLazySQLiteStorage(rec2, filepath.Join(lazyRoot, "lazy.db"), lazyRoot, false, nil); err != nil {
		t.Fatalf("RegisterLazySQLiteStorage: %v", err)
	}

	expected := expectedStorageRegistrations()
	assertStringSetsEqual(t, "expected storage registrations", expected, "eager registrations", rec1.methods)
	assertStringSetsEqual(t, "expected storage registrations", expected, "lazy registrations", rec2.methods)
	assertStringSetsEqual(t, "eager registrations", rec1.methods, "lazy registrations", rec2.methods)
}

func TestEagerPathRoutesClaimAndIncrement(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	defer func() { _ = store.Close() }()

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	tests := []struct {
		name   string
		method string
		entity string
		params map[string]any
	}{
		{
			name:   "claim tasks",
			method: "claim",
			entity: "tasks",
			params: map[string]any{
				"entity": "tasks",
				"id":     "missing-task",
				"body": map[string]any{
					"agent_id": "agent-a",
				},
			},
		},
		{
			name:   "increment agent tasks completed",
			method: "increment_tasks_completed",
			entity: "agents",
			params: map[string]any{
				"entity": "agents",
				"body": map[string]any{
					"name": "agent-a",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, err := json.Marshal(tt.params)
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}

			_, err = transport.Send(context.Background(), &Request{
				Type:      TypeRequest,
				Component: "storage",
				Method:    tt.method,
				Params:    params,
				RequestID: "t-" + tt.method,
			})
			if err == nil {
				return
			}

			var pe *ProtocolError
			if !errors.As(err, &pe) {
				t.Fatalf("unexpected non-protocol error for %s/%s: %T: %v", tt.method, tt.entity, err, err)
			}
			if strings.Contains(pe.Message, "no handler registered for storage/"+tt.method) {
				t.Fatalf("transport missing storage/%s handler: %v", tt.method, pe)
			}
			if strings.Contains(pe.Message, "no storage handler for "+tt.method+"/"+tt.entity) {
				t.Fatalf("dispatcher missing %s/%s handler: %v", tt.method, tt.entity, pe)
			}
		})
	}
}
