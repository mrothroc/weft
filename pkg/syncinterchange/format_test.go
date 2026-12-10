package syncinterchange

import (
	"errors"
	"strings"
	"testing"
)

func TestMarshalUnmarshalRoundTripPreservesProjectFields(t *testing.T) {
	env := NewEnvelope()
	env.Projects = []Project{{
		SourceID:    "source-1",
		Name:        "Project One",
		Description: "A portable project",
		Status:      "active",
		Priority:    "high",
		ProcessName: "software-engineering",
	}}

	data, err := Marshal(env)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	got, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if got.Version != Version {
		t.Fatalf("Version = %q, want %q", got.Version, Version)
	}
	if len(got.Projects) != 1 {
		t.Fatalf("Projects length = %d, want 1", len(got.Projects))
	}
	if got.Projects[0] != env.Projects[0] {
		t.Fatalf("project round-trip mismatch: got %#v want %#v", got.Projects[0], env.Projects[0])
	}
}

func TestNewEnvelopeStampsVersion(t *testing.T) {
	env := NewEnvelope()
	if env.Version != Version {
		t.Fatalf("Version = %q, want %q", env.Version, Version)
	}
}

func TestValidateVersion(t *testing.T) {
	if err := (Envelope{}).Validate(); err == nil || err.Error() != "missing interchange version" {
		t.Fatalf("empty version error = %v, want missing interchange version", err)
	}

	err := Envelope{Version: "weft.interchange/v0"}.Validate()
	if !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("unknown version error = %v, want ErrUnsupportedVersion", err)
	}
	if err == nil || err.Error() != `unsupported interchange version "weft.interchange/v0"` {
		t.Fatalf("unknown version message = %v", err)
	}

	if err := NewEnvelope().Validate(); err != nil {
		t.Fatalf("current version with zero projects: %v", err)
	}
}

func TestUnmarshalMalformedJSONReturnsError(t *testing.T) {
	if _, err := Unmarshal([]byte(`{"version":`)); err == nil {
		t.Fatal("expected malformed JSON error")
	}
}

func TestDecisionSupersededByWireCompatibility(t *testing.T) {
	env := NewEnvelope()
	env.Decisions = []Decision{{SourceID: "old", ProjectSourceID: "project", Title: "Old"}}
	data, err := Marshal(env)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(data), "superseded_by") {
		t.Fatalf("empty superseded_by was not omitted: %s", data)
	}

	decoded, err := Unmarshal([]byte(`{"version":"weft.interchange/v1","decisions":[{"source_id":"old","project_source_id":"project","title":"Old"}]}`))
	if err != nil {
		t.Fatalf("Unmarshal old envelope: %v", err)
	}
	if got := decoded.Decisions[0].SupersededBy; got != "" {
		t.Fatalf("missing superseded_by decoded as %q, want empty", got)
	}
}
