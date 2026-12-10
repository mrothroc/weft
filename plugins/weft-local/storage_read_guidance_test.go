package weftlocal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestProjectsListEmptyGuidance(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".weft")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(state, "sdlc.db")
	p, err := New(db, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("close plugin: %v", err)
		}
	})
	absent, err := p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("canonical read materialized store: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(absent, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(absent), "weft projects create") || doc["pattern_guidance"] == nil {
		t.Fatalf("missing creation guidance: %s", absent)
	}
	control, ok := coreplugin.DecodeCLIControl(absent)
	if !ok || !strings.Contains(control.Stderr, "weft projects create") || !strings.Contains(control.Stdout, "pattern_guidance") {
		t.Fatalf("missing CLI envelope: %s", absent)
	}
	if _, err := p.store.(*lazyStore).resolve(); err != nil {
		t.Fatal(err)
	}
	existing, err := p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	var other map[string]any
	if err := json.Unmarshal(existing, &other); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(doc, other) {
		t.Fatalf("empty guidance parity: absent=%s existing=%s", absent, existing)
	}
}

func TestProjectsListEmptyGuidance_QueryScope(t *testing.T) {
	for _, state := range []string{"absent", "existing-empty", "active-project", "archived-project"} {
		t.Run(state, func(t *testing.T) {
			root := t.TempDir()
			db := filepath.Join(root, ".weft", "sdlc.db")
			if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			p, err := New(db, WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Errorf("close plugin: %v", err)
				}
			})
			ctx := context.Background()
			if state != "absent" {
				if _, err := p.store.(*lazyStore).resolve(); err != nil {
					t.Fatal(err)
				}
			}
			if state == "active-project" || state == "archived-project" {
				project, err := p.store.CreateProject(ctx, model.CreateProject{Name: "demo"})
				if err != nil {
					t.Fatal(err)
				}
				if state == "archived-project" {
					status := "archived"
					if _, err := p.store.UpdateProject(ctx, project.ID, model.UpdateProject{Status: &status}); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, query := range []struct {
				name, params string
				discovery    bool
			}{
				{"default", `{"action":"list"}`, true},
				{"limit-only", `{"action":"list","limit":1}`, true},
				{"page-past-end", `{"action":"list","offset":10}`, false},
				{"active-filter", `{"action":"list","status":"active"}`, false},
				{"archived-filter", `{"action":"list","status":"archived"}`, false},
			} {
				t.Run(query.name, func(t *testing.T) {
					result, err := p.HandleRequest(ctx, "projects", json.RawMessage(query.params))
					if err != nil {
						t.Fatal(err)
					}
					var doc map[string]any
					if err := json.Unmarshal(result, &doc); err != nil {
						t.Fatal(err)
					}
					wantGuidance := query.discovery && (state == "absent" || state == "existing-empty")
					if got := doc["pattern_guidance"] != nil; got != wantGuidance {
						t.Fatalf("first-project guidance = %t, want %t: %s", got, wantGuidance, result)
					}
					if !wantGuidance && strings.Contains(string(result), "weft projects create") {
						t.Fatalf("non-catalog query has creation advice: %s", result)
					}
					if state == "absent" {
						if _, err := os.Stat(db); !os.IsNotExist(err) {
							t.Fatalf("canonical read materialized store: %v", err)
						}
					}
				})
			}
		})
	}
}
