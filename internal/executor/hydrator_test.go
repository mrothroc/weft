package executor

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestGetString_WarnsOnTypeMismatch(t *testing.T) {
	// Capture slog output via a text handler writing to a buffer.
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})
	origLogger := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(origLogger)

	t.Run("well-known key with int value logs warning", func(t *testing.T) {
		buf.Reset()
		m := map[string]any{"task_id": 42}
		result := getString(m, "task_id")
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
		if !strings.Contains(buf.String(), "WARN") {
			t.Errorf("expected WARN in log output, got %q", buf.String())
		}
		if !strings.Contains(buf.String(), "task_id") {
			t.Errorf("expected key name in log output, got %q", buf.String())
		}
	})

	t.Run("well-known key with bool value logs warning", func(t *testing.T) {
		buf.Reset()
		m := map[string]any{"task_title": true}
		result := getString(m, "task_title")
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
		if !strings.Contains(buf.String(), "WARN") {
			t.Errorf("expected WARN in log output, got %q", buf.String())
		}
	})

	t.Run("verification-step key with non-string value logs warning", func(t *testing.T) {
		// `command` is a per-verification-step well-known key (not a top-level
		// Quest key). A type mismatch there must now warn, matching getInt's
		// coverage of expected_exit_code.
		buf.Reset()
		m := map[string]any{"command": 42}
		result := getString(m, "command")
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
		if !strings.Contains(buf.String(), "WARN") {
			t.Errorf("expected WARN for verification-step key mismatch, got %q", buf.String())
		}
		if !strings.Contains(buf.String(), "command") {
			t.Errorf("expected key name in log output, got %q", buf.String())
		}
	})

	t.Run("non-well-known key with int value does not log", func(t *testing.T) {
		buf.Reset()
		m := map[string]any{"custom_field": 99}
		result := getString(m, "custom_field")
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
		if buf.Len() != 0 {
			t.Errorf("expected no log output for non-well-known key, got %q", buf.String())
		}
	})

	t.Run("well-known key with string value does not log", func(t *testing.T) {
		buf.Reset()
		m := map[string]any{"task_id": "valid-string"}
		result := getString(m, "task_id")
		if result != "valid-string" {
			t.Errorf("expected %q, got %q", "valid-string", result)
		}
		if buf.Len() != 0 {
			t.Errorf("expected no log output for correct type, got %q", buf.String())
		}
	})

	t.Run("missing key does not log", func(t *testing.T) {
		buf.Reset()
		m := map[string]any{}
		result := getString(m, "task_id")
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
		if buf.Len() != 0 {
			t.Errorf("expected no log output for missing key, got %q", buf.String())
		}
	})
}

// TestHydratorGenericContext tests the MapHydrator with non-SDLC context keys
// (e.g., medical domain keys like patient_id, scan_type).
func TestHydratorGenericContext(t *testing.T) {
	t.Run("non-SDLC keys appear in Extra", func(t *testing.T) {
		h := NewMapHydrator()
		contextMap := map[string]any{
			"task_id":          "scan-001",
			"task_title":       "Analyze MRI Scan",
			"task_description": "Process and analyze MRI scan for anomalies",
			"task_status":      "pending",
			"patient_id":       "P-12345",
			"scan_type":        "MRI-T2",
			"urgency":          "stat",
			"body_region":      "lumbar_spine",
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}

		// Verify well-known fields are mapped.
		if quest.Task.ID != "scan-001" {
			t.Errorf("Task.ID = %q, want %q", quest.Task.ID, "scan-001")
		}
		if quest.Task.Title != "Analyze MRI Scan" {
			t.Errorf("Task.Title = %q, want %q", quest.Task.Title, "Analyze MRI Scan")
		}
		if quest.Task.Status != "pending" {
			t.Errorf("Task.Status = %q, want %q", quest.Task.Status, "pending")
		}

		// Verify non-SDLC keys flow into Extra.
		if quest.Context.Extra == nil {
			t.Fatal("Extra is nil, expected non-SDLC keys")
		}
		if quest.Context.Extra["patient_id"] != "P-12345" {
			t.Errorf("Extra[patient_id] = %v, want %q", quest.Context.Extra["patient_id"], "P-12345")
		}
		if quest.Context.Extra["scan_type"] != "MRI-T2" {
			t.Errorf("Extra[scan_type] = %v, want %q", quest.Context.Extra["scan_type"], "MRI-T2")
		}
		if quest.Context.Extra["urgency"] != "stat" {
			t.Errorf("Extra[urgency] = %v, want %q", quest.Context.Extra["urgency"], "stat")
		}
		if quest.Context.Extra["body_region"] != "lumbar_spine" {
			t.Errorf("Extra[body_region] = %v, want %q", quest.Context.Extra["body_region"], "lumbar_spine")
		}
	})

	t.Run("only well-known keys produces nil Extra", func(t *testing.T) {
		h := NewMapHydrator()
		contextMap := map[string]any{
			"task_id":    "t-1",
			"task_title": "Simple Task",
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}

		if quest.Context.Extra != nil {
			t.Errorf("Extra should be nil when no unknown keys, got %v", quest.Context.Extra)
		}
	})

	t.Run("empty map produces empty quest", func(t *testing.T) {
		h := NewMapHydrator()
		quest, err := h.Hydrate(context.Background(), map[string]any{})
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		if quest.Task.ID != "" {
			t.Errorf("expected empty Task.ID, got %q", quest.Task.ID)
		}
	})

	t.Run("verification from maps and unknown keys preserved", func(t *testing.T) {
		h := NewMapHydrator()
		contextMap := map[string]any{
			"task_id":    "t-2",
			"task_title": "With Deps",
			"dependencies": []map[string]any{
				{"task_id": "d1", "title": "Prerequisite", "status": "done"},
			},
			"verification": []map[string]any{
				{"command": "echo ok", "description": "smoke test"},
			},
			"facility_code": "HOSP-A",
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}

		if len(quest.Verification) != 1 {
			t.Fatalf("Verification count = %d, want 1", len(quest.Verification))
		}
		if quest.Verification[0].Command != "echo ok" {
			t.Errorf("Verification Command = %q, want %q", quest.Verification[0].Command, "echo ok")
		}

		if quest.Context.Extra["facility_code"] != "HOSP-A" {
			t.Errorf("Extra[facility_code] = %v, want %q", quest.Context.Extra["facility_code"], "HOSP-A")
		}
		if _, ok := quest.Context.Extra["dependencies"]; !ok {
			t.Error("dependencies should remain in Extra")
		}
	})

	t.Run("extra context renders in prompt", func(t *testing.T) {
		h := NewMapHydrator()
		contextMap := map[string]any{
			"task_id":    "med-001",
			"task_title": "Process Lab Results",
			"patient_id": "P-99",
			"scan_type":  "CT",
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}

		// Verify Extra is populated for template rendering.
		if len(quest.Context.Extra) != 2 {
			t.Errorf("Extra length = %d, want 2", len(quest.Context.Extra))
		}
	})
}

// TestMapHydrator_AgentGuideAndExpectedExitCode verifies that the well-known
// top-level agent_guide key and the per-verification-step expected_exit_code
// key round-trip through MapHydrator into the typed Quest fields. This closes
// the parity gap with the plugin SDLCHydrator, which sets AgentGuide directly
// and derives ExpectedExitCode from parsed acceptance criteria.
func TestMapHydrator_AgentGuideAndExpectedExitCode(t *testing.T) {
	t.Run("native Go int exit codes round-trip", func(t *testing.T) {
		h := NewMapHydrator()
		contextMap := map[string]any{
			"task_id":     "t-guide",
			"task_title":  "With guide",
			"agent_guide": "Follow the house style.",
			"verification": []map[string]any{
				{"command": "go test ./...", "description": "tests", "expected_exit_code": 0},
				{"command": "false", "description": "expected failure", "expected_exit_code": 1},
			},
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}

		if quest.AgentGuide != "Follow the house style." {
			t.Errorf("AgentGuide = %q, want %q", quest.AgentGuide, "Follow the house style.")
		}
		if len(quest.Verification) != 2 {
			t.Fatalf("Verification count = %d, want 2", len(quest.Verification))
		}
		if quest.Verification[0].ExpectedExitCode != 0 {
			t.Errorf("Verification[0].ExpectedExitCode = %d, want 0", quest.Verification[0].ExpectedExitCode)
		}
		if quest.Verification[1].ExpectedExitCode != 1 {
			t.Errorf("Verification[1].ExpectedExitCode = %d, want 1", quest.Verification[1].ExpectedExitCode)
		}

		// agent_guide is a well-known top-level key and must NOT leak into Extra.
		if quest.Context.Extra != nil {
			if _, ok := quest.Context.Extra["agent_guide"]; ok {
				t.Error("agent_guide should be consumed as a well-known key, not appear in Extra")
			}
		}
	})

	t.Run("JSON-decoded float64 exit code round-trips", func(t *testing.T) {
		h := NewMapHydrator()
		// Simulate the type produced by JSON decoding: []any of map[string]any
		// with numbers as float64.
		contextMap := map[string]any{
			"task_id":     "t-json",
			"agent_guide": "guide text",
			"verification": []any{
				map[string]any{"command": "exit 2", "expected_exit_code": float64(2)},
			},
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		if quest.AgentGuide != "guide text" {
			t.Errorf("AgentGuide = %q, want %q", quest.AgentGuide, "guide text")
		}
		if len(quest.Verification) != 1 {
			t.Fatalf("Verification count = %d, want 1", len(quest.Verification))
		}
		if quest.Verification[0].ExpectedExitCode != 2 {
			t.Errorf("ExpectedExitCode = %d, want 2", quest.Verification[0].ExpectedExitCode)
		}
	})

	t.Run("missing expected_exit_code defaults to zero", func(t *testing.T) {
		h := NewMapHydrator()
		contextMap := map[string]any{
			"task_id": "t-default",
			"verification": []map[string]any{
				{"command": "echo ok", "description": "no exit code given"},
			},
		}

		quest, err := h.Hydrate(context.Background(), contextMap)
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		if len(quest.Verification) != 1 {
			t.Fatalf("Verification count = %d, want 1", len(quest.Verification))
		}
		if quest.Verification[0].ExpectedExitCode != 0 {
			t.Errorf("ExpectedExitCode = %d, want 0 (default)", quest.Verification[0].ExpectedExitCode)
		}
		if quest.AgentGuide != "" {
			t.Errorf("AgentGuide = %q, want empty", quest.AgentGuide)
		}
	})
}

// TestMapHydrator_LegacyKnowledgeKeysFallThrough verifies that legacy
// SDLC-shaped knowledge item keys (rationale, decision_type) are no longer
// silently consumed by the generic MapHydrator. After the removal of the
// SDLC-vocabulary shims, these keys appear in the knowledge slice items'
// neutral fields only if the caller maps them explicitly; MapHydrator reads
// only the neutral keys (kind, summary, title, id, path).
func TestMapHydrator_LegacyKnowledgeKeysFallThrough(t *testing.T) {
	h := NewMapHydrator()
	contextMap := map[string]any{
		"task_id":    "task-legacy-001",
		"task_title": "Legacy hydration",
		"knowledge": []map[string]any{
			{
				"id":            "k1",
				"title":         "Architecture decision",
				"summary":       "Use SQLite for local storage",
				"kind":          "architecture",
				"rationale":     "should be ignored since summary is present",
				"decision_type": "should be ignored since kind is present",
			},
			{
				"id":    "k2",
				"title": "Legacy-only item",
				// No summary or kind — only the legacy keys.
				// After the shim removal, summary and kind will be empty
				// because MapHydrator no longer reads rationale/decision_type.
				"rationale":     "old rationale text",
				"decision_type": "architecture",
			},
		},
	}

	quest, err := h.Hydrate(context.Background(), contextMap)
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	if len(quest.Context.Knowledge) != 2 {
		t.Fatalf("knowledge count = %d, want 2", len(quest.Context.Knowledge))
	}

	// First item: neutral keys present, so they win.
	k0 := quest.Context.Knowledge[0]
	if k0.Summary != "Use SQLite for local storage" {
		t.Errorf("k0.Summary = %q, want %q", k0.Summary, "Use SQLite for local storage")
	}
	if k0.Kind != "architecture" {
		t.Errorf("k0.Kind = %q, want %q", k0.Kind, "architecture")
	}

	// Second item: only legacy keys present — MapHydrator does NOT read
	// rationale or decision_type, so both are empty. This is the intended
	// behaviour after removing the SDLC shim: callers must use the neutral
	// keys. Legacy-only rows will be empty until the persisted data is
	// migrated or the plugin's hydrator handles the mapping.
	k1 := quest.Context.Knowledge[1]
	if k1.Summary != "" {
		t.Errorf("k1.Summary = %q, want empty (rationale shim removed)", k1.Summary)
	}
	if k1.Kind != "" {
		t.Errorf("k1.Kind = %q, want empty (decision_type shim removed)", k1.Kind)
	}
}
