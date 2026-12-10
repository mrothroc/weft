package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestEmbeddedSQLiteAbsentStorePolicy(t *testing.T) {
	for _, operation := range []string{"open", "open-and-register", "lazy-list", "lazy-ping", "lazy-create", "lazy-sql"} {
		t.Run(operation, func(t *testing.T) {
			for _, name := range []string{"alternate", "canonical"} {
				t.Run(name, func(t *testing.T) {
					root, canonical := embeddedStoreProject(t)
					selected := canonical
					if name == "alternate" {
						selected = filepath.Join(root, "uncreated", "store.db")
					}
					var raw json.RawMessage
					var closer io.Closer
					var err error
					caps := capability.New()
					transport := NewEmbeddedTransport()
					switch operation {
					case "open":
						closer, err = OpenSQLiteStore(selected, root, false)
					case "open-and-register":
						closer, err = OpenAndRegisterSQLiteStorage(transport, selected, root, false)
					default:
						lazy, registerErr := RegisterLazySQLiteStorage(transport, selected, root, false, caps)
						if registerErr != nil {
							t.Fatalf("lazy registration must succeed before first use: %v", registerErr)
						}
						closer = lazy
						assertEmbeddedStoreAbsent(t, selected)
						switch operation {
						case "lazy-list":
							raw, err = sendEmbeddedStoreRequest(t, transport, "list", `{"entity":"projects"}`)
						case "lazy-ping":
							raw, err = sendEmbeddedStoreRequest(t, transport, StorageMethodPing, `{}`)
						case "lazy-create":
							raw, err = sendEmbeddedStoreRequest(t, transport, "create", `{"entity":"projects","body":{"name":"demo"}}`)
						case "lazy-sql":
							_, err = lazy.SQLiteDB()
						}
					}
					if closer != nil {
						t.Cleanup(func() {
							if err := closer.Close(); err != nil {
								t.Error(err)
							}
						})
					}

					switch {
					case name == "alternate" && operation != "lazy-create":
						if err == nil || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
							t.Errorf("expected refusal naming %q and %q, got %v", selected, canonical, err)
						}
						assertEmbeddedStoreAbsent(t, selected, filepath.Dir(selected), canonical)
						if caps.Has("storage:local") {
							t.Error("refusal published the storage capability")
						}
					case operation == "lazy-list", operation == "lazy-ping":
						want := `{"data":[]}`
						if operation == "lazy-ping" {
							want = `{"ready":true}`
						}
						if err != nil || string(raw) != want {
							t.Errorf("canonical absent %s = %s, %v, want %s", operation, raw, err, want)
						}
						assertEmbeddedStoreAbsent(t, canonical)
						if caps.Has("storage:local") {
							t.Error("canonical empty read published the storage capability")
						}
					default:
						if err != nil {
							t.Fatal(err)
						}
						if _, err := os.Stat(selected); err != nil {
							t.Errorf("write did not create the selected store: %v", err)
						}
						if name == "alternate" {
							assertEmbeddedStoreAbsent(t, canonical)
						}
					}
				})
			}
		})
	}
}

func TestLazySQLiteStorage_CanonicalAbsentReadParity(t *testing.T) {
	root, path := embeddedStoreProject(t)
	caps := capability.New()
	transport := NewEmbeddedTransport()
	lazy, err := RegisterLazySQLiteStorage(transport, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lazy.Close() })
	controlPath := filepath.Join(root, "migrated-empty.db")
	control, err := storeinit.OpenSQLite(controlPath, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	controlTransport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(controlTransport, control); err != nil {
		t.Fatal(err)
	}

	for _, verb := range []string{"list", "get"} {
		params := `{"entity":"projects","id":"unknown"}`
		result, err := sendEmbeddedStoreRequest(t, transport, verb, params)
		expected, expectedErr := sendEmbeddedStoreRequest(t, controlTransport, verb, params)
		if !reflect.DeepEqual(err, expectedErr) || !reflect.DeepEqual(result, expected) {
			t.Errorf("%s parity differs: absent=(%s,%v) existing=(%s,%v)", verb, result, err, expected, expectedErr)
		}
	}
	if caps.Has("storage:local") {
		t.Error("empty reads published an open store")
	}
	assertEmbeddedStoreAbsent(t, path)
}

func TestLazySQLiteStorage_ReadReusesOpenedDispatcher(t *testing.T) {
	root, path := embeddedStoreProject(t)
	transport := NewEmbeddedTransport()
	lazy, err := RegisterLazySQLiteStorage(transport, path, root, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lazy.Close(); err != nil {
			t.Errorf("close lazy storage: %v", err)
		}
	})
	if err := lazy.open(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	lazy.dispatcher.register("list", "projects", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`[]`), nil
	})
	req := &Request{Component: "storage", Method: "list", Params: json.RawMessage(`{"entity":"projects"}`)}
	if _, err := transport.Send(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("read bypassed published dispatcher: calls=%d", calls)
	}
}

func embeddedStoreProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	state := filepath.Join(root, ".weft")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(state, "sdlc.db")
}

func sendEmbeddedStoreRequest(t *testing.T, transport *EmbeddedTransport, method, params string) (json.RawMessage, error) {
	t.Helper()
	response, err := transport.Send(t.Context(), &Request{Component: "storage", Method: method, Params: json.RawMessage(params)})
	if err != nil {
		return nil, err
	}
	return response.Result, nil
}

func assertEmbeddedStoreAbsent(t *testing.T, selected string, extra ...string) {
	t.Helper()
	for _, path := range append([]string{selected, selected + "-wal", selected + "-shm", selected + "-journal"}, extra...) {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %q to stay absent, stat error = %v", path, err)
		}
	}
}
