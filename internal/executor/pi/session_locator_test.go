package pi

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

// retainedOpaqueRun is a caller-minted opaque RunID that would escape the
// retained root if it were joined raw.
const retainedOpaqueRun = "../../outside/run"

func retainedRequest(t *testing.T, source string, resume *coreexecutor.AffinitySession) *executor.NativeSessionRequest {
	t.Helper()
	directory, err := coreexecutor.RetainedSessionDirectory(source, retainedOpaqueRun)
	if err != nil {
		t.Fatal(err)
	}
	return &executor.NativeSessionRequest{Directory: directory, Principal: "author", PortabilityScope: "scope", SourceRoot: source, RunID: retainedOpaqueRun, Resume: resume}
}

func physicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func treeEntries(t *testing.T, dir string) []string {
	t.Helper()
	var entries []string
	if err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		entries = append(entries, path+" "+info.Mode().String())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

// The fake engine receives a file directly beneath the encoded directory, and the
// opaque RunID never selects a path of its own.
func TestPiRetainedSessionUsesEncodedDirectory(t *testing.T) {
	binary, _ := nativePiFake(t)
	source, workspace := physicalTemp(t), physicalTemp(t)
	request := retainedRequest(t, source, nil)
	adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(executor.ExecutorConfig{Name: "engine-p", Model: "model-a", Invocation: &executor.InvocationSettings{Session: request}})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := adapter.Execute(t.Context(), workspace, &executor.Quest{})
	if err != nil {
		t.Fatal(err)
	}
	var locator string
	for ev := range ch {
		if native, ok := ev.(executor.NativeSessionEvent); ok {
			locator = native.Session.Locator
		}
	}
	if filepath.Dir(locator) != request.Directory || filepath.Dir(request.Directory) != filepath.Join(source, ".weft", "run-sessions") {
		t.Fatalf("session file %q is not directly beneath the encoded directory %q", locator, request.Directory)
	}
	if _, err = os.Lstat(filepath.Join(filepath.Dir(source), "outside")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("opaque run ID created a directory outside the source", err)
	}
}

// Every refusal happens before mkdir, file creation or engine launch, and leaves
// an outside tree untouched.
func TestPiRetainedSessionContainmentBeforeEffects(t *testing.T) {
	historical := func(source string) *coreexecutor.AffinitySession {
		raw := filepath.Join(source, ".weft", "run-sessions", "legacy-run")
		return &coreexecutor.AffinitySession{Engine: "engine-p", AdapterVersion: "pi-session-v3", SessionID: "native-pi", Locator: filepath.Join(raw, "session.jsonl"), Principal: "author", PortabilityScope: "scope"}
	}
	for name, mutate := range map[string]func(t *testing.T, source, outside string, r *executor.NativeSessionRequest){
		"raw join directory": func(t *testing.T, source, _ string, r *executor.NativeSessionRequest) {
			r.Directory = filepath.Join(source, ".weft", "run-sessions", r.RunID)
		},
		"wrong source": func(t *testing.T, _, outside string, r *executor.NativeSessionRequest) {
			r.SourceRoot = outside
		},
		"wrong run": func(t *testing.T, _, _ string, r *executor.NativeSessionRequest) {
			r.RunID = "another-run"
		},
		"symlinked run-sessions": func(t *testing.T, source, outside string, r *executor.NativeSessionRequest) {
			if err := os.Mkdir(filepath.Join(source, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(source, ".weft", "run-sessions")); err != nil {
				t.Fatal(err)
			}
		},
		"symlinked .weft": func(t *testing.T, source, outside string, r *executor.NativeSessionRequest) {
			if err := os.Symlink(outside, filepath.Join(source, ".weft")); err != nil {
				t.Fatal(err)
			}
		},
		"foreign resume parent": func(t *testing.T, _, outside string, r *executor.NativeSessionRequest) {
			r.Resume = historical(outside)
			r.Resume.Locator = filepath.Join(outside, "session.jsonl")
		},
		"historical raw locator": func(t *testing.T, source, _ string, r *executor.NativeSessionRequest) {
			r.Resume = historical(source)
		},
	} {
		t.Run(name, func(t *testing.T) {
			binary, record := nativePiFake(t)
			source, outside, workspace := physicalTemp(t), physicalTemp(t), physicalTemp(t)
			request := retainedRequest(t, source, nil)
			mutate(t, source, outside, request)
			before, outsideBefore := treeEntries(t, source), treeEntries(t, outside)
			_, err := prepareSession(request, workspace)
			var refused *executor.SessionResumeError
			if !errors.As(err, &refused) {
				t.Fatalf("prepareSession accepted: %v", err)
			}
			adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(executor.ExecutorConfig{Name: "engine-p", Model: "model-a", Invocation: &executor.InvocationSettings{Session: request}})
			if err == nil {
				if _, err = adapter.Execute(t.Context(), workspace, &executor.Quest{}); err == nil {
					t.Fatal("adapter executed an unsafe retained session")
				}
			}
			if _, err = os.Stat(record); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("engine launched", err)
			}
			if after := treeEntries(t, source); len(after) != len(before) {
				t.Fatalf("refusal changed the source tree: %q -> %q", before, after)
			}
			if after := treeEntries(t, outside); len(after) != len(outsideBefore) {
				t.Fatalf("refusal changed the outside tree: %q -> %q", outsideBefore, after)
			}
		})
	}
}

// A historical raw directory that already holds a valid session is not searched,
// migrated or resumed, even when the encoded directory exists: resume refuses for
// inspection and no fresh session is substituted.
func TestPiHistoricalRawLocatorFailsClosed(t *testing.T) {
	source, workspace := physicalTemp(t), physicalTemp(t)
	request := retainedRequest(t, source, nil)
	raw := filepath.Join(source, ".weft", "run-sessions", "legacy-run")
	for _, dir := range []string{raw, request.Directory} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(raw, "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session","version":3,"id":"native-pi","timestamp":"2026-10-20T00:00:00.000Z","cwd":"`+workspace+`"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	request.Resume = &coreexecutor.AffinitySession{Engine: "engine-p", AdapterVersion: "pi-session-v3", SessionID: "native-pi", Locator: path, Principal: "author", PortabilityScope: "scope"}
	before := treeEntries(t, source)
	if got, err := prepareSession(request, workspace); err == nil {
		t.Fatalf("historical raw locator resumed: %q", got)
	}
	if after := treeEntries(t, source); len(after) != len(before) {
		t.Fatalf("refusal changed the tree: %q -> %q", before, after)
	}
}

// Staged native use cannot treat absent source or run metadata as support.
func TestPiNativeSessionRequiresRetainedMetadata(t *testing.T) {
	source := physicalTemp(t)
	for name, mutate := range map[string]func(*executor.NativeSessionRequest){
		"no source": func(r *executor.NativeSessionRequest) { r.SourceRoot = "" },
		"no run":    func(r *executor.NativeSessionRequest) { r.RunID = "" },
		"raw join": func(r *executor.NativeSessionRequest) {
			r.Directory = filepath.Join(r.SourceRoot, ".weft", "run-sessions", r.RunID)
		},
	} {
		request := retainedRequest(t, source, nil)
		mutate(request)
		if _, err := NewAdapterFactory(func(string) (string, error) { return "pi", nil })(executor.ExecutorConfig{Name: "engine-p", Model: "model-a", Invocation: &executor.InvocationSettings{Session: request}}); err == nil {
			t.Fatalf("%s: native session accepted", name)
		}
	}
}
