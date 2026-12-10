package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func TestM0OwnerOrder(t *testing.T) {
	a := M0OwnerKey{OwnerID: "native-history", AttachmentIdentity: "a"}
	b := M0OwnerKey{OwnerID: "native-history", AttachmentIdentity: "b"}
	for _, tc := range []struct {
		name   string
		keys   []M0OwnerKey
		reason string
	}{
		{"distinct", []M0OwnerKey{a, b}, ""},
		{"duplicate", []M0OwnerKey{a, a}, "owner_duplicate"},
		{"reordered", []M0OwnerKey{b, a}, "owner_order"},
	} {
		t.Run(tc.name, func(t *testing.T) { err := CheckM0OwnerOrder(tc.keys); m0RequireVectorReason(t, err, tc.reason) })
	}
}
func m0RequireVectorReason(t *testing.T, err error, reason string) {
	t.Helper()
	if reason == "" {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	var cause *M0VectorError
	if !errors.As(err, &cause) || cause.Reason != reason {
		t.Fatalf("vector reason: want %s got %v", reason, err)
	}
}
func TestM0IssuerEpoch(t *testing.T) {
	s := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: "store", Root: "/root"}, SessionID: "session", Epoch: "2", PrincipalID: "operator"}
	slot := M0EpochSlot{Session: s}
	if err := CheckM0IssuerSession(slot, s); err != nil {
		t.Fatal(err)
	}
	old := s
	old.Epoch = "1"
	m0RequireVectorReason(t, CheckM0IssuerSession(slot, old), "epoch_mismatch")
}
func TestM0BeginRegistryOrder(t *testing.T) {
	a := public.MaintenanceSource{SourceID: "a"}
	b := public.MaintenanceSource{SourceID: "b"}
	x := public.MaintenanceTarget{OwnerID: "native-history", StoreID: "x", Root: "/root"}
	y := public.MaintenanceTarget{OwnerID: "provider", StoreID: "y", Root: "/root"}
	req := public.MaintenanceRequest{Sources: []public.MaintenanceSource{a, b}, Targets: []public.MaintenanceTarget{x, y}}
	other := req
	if err := CheckM0BeginRegistries([]public.MaintenanceRequest{req, other}); err != nil {
		t.Fatalf("identical ordered registries refused: %v", err)
	}
	other.Sources = slices.Clone(req.Sources)
	slices.Reverse(other.Sources)
	err := CheckM0BeginRegistries([]public.MaintenanceRequest{req, other})
	begins := 0
	if err == nil {
		begins = 2
	}
	if begins != 0 {
		t.Fatal("independent issuer registry began a prefix")
	}
	m0RequireVectorReason(t, err, "registry_order")
	req.Sources = slices.Clone(other.Sources)
	req.Targets = []public.MaintenanceTarget{y, x}
	other.Targets = slices.Clone(req.Targets)
	if err := CheckM0BeginRegistries([]public.MaintenanceRequest{req, other}); err != nil {
		t.Fatalf("uniformly permuted registry refused: %v", err)
	}
	other.Targets = []public.MaintenanceTarget{x, y}
	m0RequireVectorReason(t, CheckM0BeginRegistries([]public.MaintenanceRequest{req, other}), "registry_order")
}

// These are neutral-codec fixtures, not a claim of native owner issuance.
func m0VectorFixture(t *testing.T) (M0OwnerRegistry, public.MaintenanceSession, []M0ProofView) {
	return m0VectorFixtureRegistry(t, false)
}
func m0VectorFixtureRegistry(t *testing.T, permute bool) (M0OwnerRegistry, public.MaintenanceSession, []M0ProofView) {
	t.Helper()
	sources := []public.MaintenanceSource{}
	targets := []public.MaintenanceTarget{}
	digest := public.MaintenanceBytesDigest([]byte("fixture"))
	for i := 0; i < 3; i++ {
		for _, role := range []string{"native-history", "provider"} {
			identity := fmt.Sprintf("%s-%d", role, i)
			target := public.MaintenanceTarget{OwnerID: role, StoreID: identity, Root: fmt.Sprintf("/project/%d", i)}
			targets = append(targets, target)
			kinds := []string{"provider"}
			if role == "native-history" {
				kinds = []string{"history", "admission", "adhoc"}
			}
			for _, kind := range kinds {
				id := kind + ":" + identity
				query, e := EncodeSourceQuery(SourceQuery{Version: 1, SourceID: id, Representation: "rows"})
				if e != nil {
					t.Fatal(e)
				}
				sources = append(sources, public.MaintenanceSource{SourceID: id, OwnerID: role, StoreID: identity, Root: target.Root, Identity: identity, Aliases: []string{}, SchemaDigest: digest, LogicalDigest: digest, ExportDigest: digest, PreconditionDigest: digest, PreconditionsClear: true, InventoryRequest: query, SnapshotRequest: query, Payload: query})
			}
		}
	}
	if permute {
		slices.Reverse(sources)
		slices.Reverse(targets)
	}
	manifest, err := public.MaintenanceManifestDigest("plan", sources, targets)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := BuildM0OwnerRegistry(sources, targets)
	if err != nil {
		t.Fatal(err)
	}
	payload := public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Data: []byte(`{}`), Digest: public.MaintenanceBytesDigest([]byte(`{}`))}
	scope := public.MaintenanceSession{Plan: public.MaintenancePlanRef{PlanID: "plan", ManifestDigest: manifest, Digest: payload.Digest}, SessionID: "session", PrincipalID: "operator", Epoch: "0"}
	views := []M0ProofView{}
	for _, owner := range registry.Owners() {
		session := scope
		session.Target = owner.Target
		request := public.MaintenanceRequest{Version: 1, Session: session, OperationID: "begin:" + owner.Key.AttachmentIdentity, Sources: sources, Targets: targets, Payload: payload}
		command, e := public.MaintenanceRequestDigest(public.MethodMaintenanceSessionBegin, request)
		if e != nil {
			t.Fatal(e)
		}
		session.Epoch = "1"
		heads := []public.MaintenanceCheckpoint{}
		receiptID := "receipt:" + owner.Key.AttachmentIdentity
		for _, source := range sources {
			if source.Identity == owner.Key.AttachmentIdentity {
				head := public.MaintenanceCheckpoint{Target: owner.Target, Plan: scope.Plan, SourceID: source.SourceID, SourceIdentity: source.Identity, SourceDigest: source.LogicalDigest, SchemaDigest: source.SchemaDigest, ExportDigest: source.ExportDigest, CauseReceiptID: receiptID}
				head.Digest, e = public.MaintenanceCheckpointDigest(head)
				if e != nil {
					t.Fatal(e)
				}
				heads = append(heads, head)
			}
		}
		result := public.MaintenanceResult{Version: 1, Session: session, Phase: "maintenance", Sources: []public.MaintenanceSource{}, Checkpoints: heads, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: payload}
		receipt := public.MaintenanceReceipt{ReceiptID: receiptID, OperationID: request.OperationID, CommandDigest: command, Epoch: "1", AcknowledgedAt: timefmt.Format(time.Unix(1700000000, 0)), PayloadDigest: payload.Digest, BeforeCheckpoints: []public.MaintenanceCheckpoint{}, AfterCheckpoints: heads}
		result.Receipts = []public.MaintenanceReceipt{receipt}
		result.Receipts[0].ResultDigest, e = public.MaintenanceResultDigest(public.MethodMaintenanceSessionBegin, result)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := public.EncodeMaintenanceResult(public.MethodMaintenanceSessionBegin, result)
		if e != nil {
			t.Fatal(e)
		}
		rows := SourceRows{Version: 1, SourceID: owner.ImageSourceID, SchemaDigest: digest, RecordFormats: []string{public.MethodMaintenanceSessionBegin}, RecordIDs: []string{public.MethodMaintenanceSessionBegin + ":" + public.MaintenanceBytesDigest(raw)}, Ordinals: []uint64{0}, Records: [][]byte{raw}}
		var head public.MaintenanceCheckpoint
		for _, h := range heads {
			if h.SourceID == owner.ImageSourceID {
				head = h
			}
		}
		image := public.MaintenanceExport{Issuer: owner.Target, PlanID: "plan", ManifestDigest: manifest, SourceID: owner.ImageSourceID, SourceIdentity: owner.Key.AttachmentIdentity, ArtifactID: "artifact:" + owner.Key.AttachmentIdentity, ArtifactDigest: digest, Checkpoint: head, Kind: "snapshot", Complete: true}
		imageID := m0VectorHash([]any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest})
		exported := image
		exported.Kind = "records"
		exported.RecordCount = 1
		exported.TotalRecords = 1
		exported.SnapshotID = "m0v:" + m0VectorHash([]any{1, owner.ImageSourceID, "session-proof", imageID})
		exported.DatasetDigest = m0VectorHash([]any{1, owner.ImageSourceID, "session-proof", imageID, m0VectorHash(rows)})
		exported.Payload, e = EncodeSourceRows(rows)
		if e != nil {
			t.Fatal(e)
		}
		views = append(views, M0ProofView{Image: image, Export: exported, Rows: rows})
	}
	return registry, scope, views
}
func TestM0EpochVector(t *testing.T) {
	registry, scope, views := m0VectorFixture(t)
	slots, err := DecodeM0EpochVector(registry, scope, views)
	if err != nil || len(slots) != 6 {
		t.Fatalf("complete neutral vector refused: %v", err)
	}
	missing := append(append([]M0ProofView{}, views[:2]...), views[3:]...)
	_, err = DecodeM0EpochVector(registry, scope, missing)
	m0RequireVectorReason(t, err, "owner_missing")
	duplicated := append(append([]M0ProofView{}, views[:2]...), views[1:]...)
	_, err = DecodeM0EpochVector(registry, scope, duplicated)
	m0RequireVectorReason(t, err, "owner_duplicate")
	reordered := slices.Clone(views)
	reordered[1], reordered[2] = reordered[2], reordered[1]
	_, err = DecodeM0EpochVector(registry, scope, reordered)
	m0RequireVectorReason(t, err, "owner_order")
	raw, err := json.Marshal(slots)
	if err != nil || len(raw) == 0 {
		t.Fatal("neutral vector fixture serialization", err)
	}
}
func TestM0OwnerRegistry(t *testing.T) {
	registry, _, _ := m0VectorFixture(t)
	if len(registry.Owners()) != 6 {
		t.Fatal("same-role physical owners collapsed")
	}
	sources := registry.sources
	targets := registry.targets
	_, err := BuildM0OwnerRegistry(sources, append(slices.Clone(targets), targets[0]))
	m0RequireVectorReason(t, err, "owner_duplicate")
	_, err = BuildM0OwnerRegistry(sources[1:], targets)
	m0RequireVectorReason(t, err, "owner_missing")
}

func TestM0UniformRegistryProofOrder(t *testing.T) {
	registry, scope, views := m0VectorFixtureRegistry(t, true)
	slots, err := DecodeM0EpochVector(registry, scope, views)
	if err != nil || len(slots) != 6 {
		t.Fatalf("uniformly permuted Begin proofs refused: %v", err)
	}
}

func TestM0VectorCause(t *testing.T) {
	registry, scope, views := m0VectorFixture(t)
	_, err := DecodeM0EpochVector(registry, scope, views[1:])
	var cause *M0VectorError
	if !errors.As(err, &cause) || cause.Reason != "owner_missing" || cause.Slot != 0 {
		t.Fatalf("vector cause was erased: %v", err)
	}
	for _, owner := range registry.Owners() {
		if strings.Contains(err.Error(), owner.Target.Root) || strings.Contains(err.Error(), owner.Key.AttachmentIdentity) {
			t.Fatal("vector cause disclosed source details")
		}
	}
}
