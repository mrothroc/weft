// Coverage for command_builder.pickPositionalIDProperty.
//
// The picker is the single core seam where a CLI subcommand decides whether
// to accept a positional arg and which schema property to bind it to. These
// tests lock in:
//
//   - canonical `id` is the only domain-agnostic default;
//   - the manifest-supplied positional_id name wins when present in the
//     schema (the seam plugins use to declare domain-named IDs without
//     leaking vocabulary into core);
//   - a bogus override (typo / stale manifest) falls back to `id` rather
//     than silently disabling positional pass-through;
//   - schemas with neither `id` nor a valid override return "" so the
//     subcommand stays cobra.NoArgs.
package pluginproxy

import "testing"

func TestPickPositionalIDProperty_CanonicalIDDefault(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"id":     map[string]any{"type": "string"},
			"status": map[string]any{"type": "string"},
		},
	}
	if got := pickPositionalIDProperty(schema, ""); got != "id" {
		t.Fatalf("canonical id should win; got %q", got)
	}
}

func TestPickPositionalIDProperty_ManifestOverrideWins(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"id":            map[string]any{"type": "string"},
			"experiment_id": map[string]any{"type": "string"},
		},
	}
	if got := pickPositionalIDProperty(schema, "experiment_id"); got != "experiment_id" {
		t.Fatalf("manifest override should win over canonical id; got %q", got)
	}
}

func TestPickPositionalIDProperty_ManifestOverrideUsedWhenNoID(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"pipeline_id": map[string]any{"type": "string"},
		},
	}
	if got := pickPositionalIDProperty(schema, "pipeline_id"); got != "pipeline_id" {
		t.Fatalf("manifest override should select pipeline_id; got %q", got)
	}
}

func TestPickPositionalIDProperty_BogusOverrideFallsBackToID(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"id": map[string]any{"type": "string"},
		},
	}
	// Manifest names a property the schema doesn't expose (typo, stale
	// manifest). The default canonical-id fallback keeps the subcommand
	// usable instead of silently dropping positional pass-through.
	if got := pickPositionalIDProperty(schema, "nonexistent_id"); got != "id" {
		t.Fatalf("bogus override should fall back to id; got %q", got)
	}
}

func TestPickPositionalIDProperty_NoIDAndNoOverrideReturnsEmpty(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"status": map[string]any{"type": "string"},
		},
	}
	if got := pickPositionalIDProperty(schema, ""); got != "" {
		t.Fatalf("schema without id should return empty; got %q", got)
	}
}

func TestPickPositionalIDProperty_BogusOverrideAndNoIDReturnsEmpty(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"status": map[string]any{"type": "string"},
		},
	}
	if got := pickPositionalIDProperty(schema, "nonexistent_id"); got != "" {
		t.Fatalf("bogus override + no id should return empty; got %q", got)
	}
}

// TestPickPositionalIDProperty_RejectsSDLCVocabularyByDefault is the
// purity assertion: the picker MUST NOT recognize SDLC-named IDs
// (task_id, release_id, etc.) absent an explicit manifest override OR a
// generic `x-weft-cli-aliases:["id"]` declaration on the property.
// Domain vocabulary belongs in plugin manifests / schema declarations
// ONLY per the "core is a domain-neutral runner" invariant.
func TestPickPositionalIDProperty_RejectsSDLCVocabularyByDefault(t *testing.T) {
	for _, idField := range []string{
		"task_id", "release_id", "design_id", "dependency_id",
		"project_id", "epic_id", "journey_id",
	} {
		t.Run(idField, func(t *testing.T) {
			schema := map[string]any{
				"properties": map[string]any{
					idField: map[string]any{"type": "string"},
				},
			}
			if got := pickPositionalIDProperty(schema, ""); got != "" {
				t.Fatalf("core picker must not auto-bind SDLC vocabulary %q; got %q", idField, got)
			}
		})
	}
}

// TestPickPositionalIDProperty_IDAliasingPropertyRecognized locks in
// resolution rule (3): a property that declares the GENERIC `id` alias
// token via `x-weft-cli-aliases` is the schema's own way of saying "this
// entity-qualified property IS the id" — so the picker binds the
// positional to it even though no bare `id` property exists. The key the
// picker keys off is the generic literal "id" in the alias list, NOT the
// domain-named property, so core stays vocabulary-free.
func TestPickPositionalIDProperty_IDAliasingPropertyRecognized(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"task_id": map[string]any{
				"type":               "string",
				"x-weft-cli-aliases": []any{"id"},
			},
			"status": map[string]any{"type": "string"},
		},
	}
	if got := pickPositionalIDProperty(schema, ""); got != "task_id" {
		t.Fatalf("property aliasing generic id should be the positional target; got %q", got)
	}
}

// TestPickPositionalIDProperty_BareIDWinsOverAlias asserts precedence:
// when a schema carries BOTH a bare `id` and an entity-qualified property
// that aliases `id`, the bare `id` (rule 2) wins over the alias (rule 3).
func TestPickPositionalIDProperty_BareIDWinsOverAlias(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"id": map[string]any{"type": "string"},
			"task_id": map[string]any{
				"type":               "string",
				"x-weft-cli-aliases": []any{"id"},
			},
		},
	}
	if got := pickPositionalIDProperty(schema, ""); got != "id" {
		t.Fatalf("bare id should win over id-aliasing property; got %q", got)
	}
}

// TestPickPositionalIDProperty_ManifestOverrideWinsOverAlias asserts the
// manifest override (rule 1) still wins over an id-aliasing property.
func TestPickPositionalIDProperty_ManifestOverrideWinsOverAlias(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"experiment_id": map[string]any{"type": "string"},
			"task_id": map[string]any{
				"type":               "string",
				"x-weft-cli-aliases": []any{"id"},
			},
		},
	}
	if got := pickPositionalIDProperty(schema, "experiment_id"); got != "experiment_id" {
		t.Fatalf("manifest override should win over id-aliasing property; got %q", got)
	}
}

// TestPickPositionalIDProperty_AliasWithoutIDTokenIgnored asserts a
// property that declares SOME alias but not the generic `id` token is not
// auto-bound (purity: only the generic id token opts a property in).
func TestPickPositionalIDProperty_AliasWithoutIDTokenIgnored(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"task_id": map[string]any{
				"type":               "string",
				"x-weft-cli-aliases": []any{"name"},
			},
		},
	}
	if got := pickPositionalIDProperty(schema, ""); got != "" {
		t.Fatalf("property aliasing a non-id token must not be auto-bound; got %q", got)
	}
}
