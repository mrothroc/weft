package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
)

func largeEffectManifestRecord(t *testing.T, objects int) (*WorktreeRecord, string) {
	t.Helper()
	_, ws := resultFixture(t)
	ids := make([]string, objects)
	for i := range ids {
		ids[i] = fmt.Sprintf("%040x", i+1) // fixed width, so already sorted and unique
	}
	m := &effectManifest{Version: effectAttributionVersion, RunID: "run", WorkspaceID: "workspace", CommonDir: "/common", Branch: "weft/branch", Identity: "identity", Format: "sha1", Baseline: ids}
	digest, err := writeEffectManifest(ws.RootDir, m)
	if err != nil {
		t.Fatal(err)
	}
	path, err := effectManifestPath(ws.RootDir, digest)
	if err != nil {
		t.Fatal(err)
	}
	return &WorktreeRecord{
		RootDir: ws.RootDir, RunID: m.RunID, WorkspaceID: m.WorkspaceID, CommonDir: m.CommonDir, Branch: m.Branch,
		ExternalEffect: &ExternalEffectRecord{AttributionVersion: effectAttributionVersion, ManifestDigest: digest},
	}, path
}

// A repository with about 100,000 objects writes a manifest above jsonstrict's
// default decode limit but below the aggregate read limit. It must read back:
// the read and decode limits come from the same constant.
func TestEffectManifestBetweenDecodeDefaultAndAggregateLimitRoundTrips(t *testing.T) {
	record, path := largeEffectManifestRecord(t, 100_000)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= jsonstrict.DefaultMaxBytes || info.Size() > effectAggregateLimit {
		t.Fatalf("fixture manifest is %d bytes, want between %d and %d", info.Size(), jsonstrict.DefaultMaxBytes, effectAggregateLimit)
	}
	manifest, err := readEffectManifest(record)
	if err != nil {
		t.Fatalf("manifest of %d bytes did not round-trip: %v", info.Size(), err)
	}
	if len(manifest.Baseline) != 100_000 {
		t.Fatalf("baseline has %d objects, want 100000", len(manifest.Baseline))
	}
}

// The aggregate limit still bounds what is read: a manifest file over it is
// refused before any decode.
func TestEffectManifestOverAggregateLimitRefused(t *testing.T) {
	record, path := largeEffectManifestRecord(t, 1)
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(effectAggregateLimit + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readEffectManifest(record); err == nil || !strings.Contains(err.Error(), "attribution manifest unavailable") {
		t.Fatalf("manifest over the aggregate limit was not refused at read: %v", err)
	}
}

// When the pending attribution evidence cannot be read after the engine ran,
// the refusal must say why, not only that recovery is required.
func TestPostEngineEvidenceRefusalLogsCause(t *testing.T) {
	ws, _, _ := effectPublicationFixture(t)
	first := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	if _, err := executeObservedFixture(t.Context(), t.Context(), first, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	second := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		manifests, err := filepath.Glob(filepath.Join(filepath.Dir(w.RootDir), "attribution-*.json"))
		if err != nil || len(manifests) == 0 {
			t.Fatalf("no pending attribution manifest to disturb: %v %v", manifests, err)
		}
		for _, manifest := range manifests {
			// World-readable evidence is unsafe, so the post-engine check cannot use it.
			if err := os.Chmod(manifest, 0644); err != nil {
				t.Fatal(err)
			}
		}
		return gate.StageOutput{Data: "must not escape"}, nil
	}}
	output, err := executeObservedFixture(t.Context(), t.Context(), second, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if output.Data != nil || !errors.As(err, &recovery) || recovery.Evidence.Reason != "evidence_unavailable" {
		t.Fatalf("unreadable pending evidence was not refused as evidence_unavailable: %+v %v", output, err)
	}
	if !strings.Contains(logs.String(), "attribution manifest unavailable") {
		t.Fatalf("refusal did not log its cause; logs:\n%s", logs)
	}
}
