package executor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectRecordV4Compatibility(t *testing.T) {
	for _, mode := range []string{"unstarted_upgrade", "started_refused", "settled_cleanup", "closed_schema"} {
		t.Run(mode, func(t *testing.T) {
			p, ws := resultFixture(t)
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			r, err := readWorktreeRecord(path)
			if err != nil {
				t.Fatal(err)
			}
			r.Version = 4
			if mode != "unstarted_upgrade" {
				digest := strings.Repeat("a", 64)
				r.ExternalEffect = &ExternalEffectRecord{Scope: ExternalEffectScope, Ordinal: 1, Status: "unchanged", ConfigDigest: digest, BaselineDigest: digest, PostDigest: digest}
			}
			if err := writeWorktreeRecord(path, *r); err != nil {
				t.Fatal(err)
			}
			if _, ok := r.LeaseReference(); !ok {
				t.Fatal("historical lease identity lost")
			}
			if mode == "closed_schema" {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var wire map[string]any
				if err := json.Unmarshal(data, &wire); err != nil {
					t.Fatal(err)
				}
				wire["external_effect"].(map[string]any)["attribution_version"] = 1
				if err := writeWorktreeJSON(path, wire); err != nil {
					t.Fatal(err)
				}
				if _, err := readWorktreeRecord(path); err == nil {
					t.Fatal("v4 decoder accepted attribution fields")
				}
				return
			}
			if mode == "settled_cleanup" {
				if err := p.Cleanup(t.Context(), ws); err != nil {
					t.Fatalf("historical settled cleanup refused: %v", err)
				}
				if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
					t.Fatal("historical tree survived checked cleanup")
				}
				return
			}
			calls := 0
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { calls++; return gate.StageOutput{}, nil }}
			_, err = executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			if mode == "started_refused" {
				var recovery *ExternalEffectRecoveryError
				if !errors.As(err, &recovery) || calls != 0 {
					t.Fatalf("historical started record rebaselined: calls=%d err=%v", calls, err)
				}
			} else {
				if err != nil || calls != 1 {
					t.Fatalf("unstarted upgrade failed: calls=%d err=%v", calls, err)
				}
				current, err := readWorktreeRecord(path)
				if err != nil || current.Version != WorktreeRecordVersion || current.ExternalEffect.AttributionVersion != effectAttributionVersion {
					t.Fatalf("upgrade evidence absent: %+v %v", current, err)
				}
				if err := p.Cleanup(t.Context(), ws); err != nil {
					t.Fatalf("settled manifests prevented cleanup: %v", err)
				}
			}
		})
	}
}

func TestExternalEffectRecordV5RejectsIncompleteEvidence(t *testing.T) {
	for _, mode := range []string{"started_without_manifest", "future_attribution", "unstarted_with_manifest"} {
		t.Run(mode, func(t *testing.T) {
			_, ws := resultFixture(t)
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			r, err := readWorktreeRecord(path)
			if err != nil {
				t.Fatal(err)
			}
			r.Version = worktreeRecordAttributionVersion
			switch mode {
			case "started_without_manifest":
				digest := strings.Repeat("a", 64)
				r.ExternalEffect = &ExternalEffectRecord{Scope: ExternalEffectScope, Status: "unchanged", Ordinal: 1, ConfigDigest: digest, BaselineDigest: digest, PostDigest: digest}
			case "future_attribution":
				r.ExternalEffect.AttributionVersion = effectAttributionVersion + 1
			case "unstarted_with_manifest":
				r.ExternalEffect.AttributionVersion = effectAttributionVersion
				r.ExternalEffect.ManifestDigest = strings.Repeat("a", 64)
			}
			if err := writeWorktreeJSON(path, r); err != nil {
				t.Fatal(err)
			}
			if _, err := readWorktreeRecord(path); err == nil {
				t.Fatal("v5 decoder accepted incomplete attribution evidence")
			}
		})
	}
}
