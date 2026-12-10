package escalation

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0NativeWitnessBasis(t *testing.T) {
	target := public.MaintenanceTarget{OwnerID: "native-history", StoreID: "a", Root: "/a"}
	state := sqliteguard.State{Epoch: 1, Plan: sqliteguard.Plan{ID: "plan", Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{Target: target, SessionID: "session", Epoch: "0"}, Sources: []public.MaintenanceSource{{SourceID: "history:a", OwnerID: "native-history", StoreID: "a", Root: "/a", Identity: "a"}, {SourceID: "history:b", OwnerID: "native-history", StoreID: "b", Root: "/b", Identity: "b"}}}}}
	issuer := state.Plan.Maintenance.Session
	issuer.Target.StoreID = "b"
	issuer.Target.Root = "/b"
	issuer.Epoch = "2"
	issuer.Plan.Digest = "different"
	slot := maintenance.M0EpochSlot{Session: issuer}
	basis, err := m0WitnessBasis(state, slot)
	if err != nil {
		t.Fatal(err)
	}
	if basis.Plan.Maintenance.Session.Target != issuer.Target {
		t.Fatal("native witness basis used receiver target")
	}
	if basis.Plan.Maintenance.Session.Plan != issuer.Plan {
		t.Fatal("native witness basis used receiver plan")
	}
	if basis.Epoch != 2 || basis.Plan.Maintenance.Session.Epoch != "2" {
		t.Fatal("native witness basis used receiver epoch")
	}
	if state.Epoch != 1 || state.Plan.Maintenance.Session.Target != target || !reflect.DeepEqual(state.Plan.Maintenance.Sources, basis.Plan.Maintenance.Sources) {
		t.Fatal("native witness basis mutated receiver")
	}
	if _, err = m0OwnSource(state, "history:a"); err != nil {
		t.Fatal(err)
	}
	if _, err = m0OwnSource(state, "history:b"); err == nil {
		t.Fatal("foreign native source selected")
	}
}

// Frozen coverage fixture from H-B c6311bb3a, derived from its actual ordered
// production coverage records. This is a direct revision-comparison control.
func TestM0NativeCoverageRevision(t *testing.T) {
	const historical = "1e22c048c400a20573b2e382b150b97b548859645acd778c80d6244736441038"
	source := public.MaintenanceSource{SourceID: "history:a", OwnerID: "native-history", StoreID: "a", Root: "/project", Identity: "a", LogicalDigest: "observed"}
	current, err := m0NativePrecondition(source.Identity, "namespace", "/project", source.LogicalDigest)
	if err != nil {
		t.Fatal(err)
	}
	source.PreconditionDigest = current
	plan := sqliteguard.Plan{ProviderNamespace: "namespace", RepoRoot: "/project", Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: "a", Root: "/project"}, SessionID: "retained-session"}, Sources: []public.MaintenanceSource{source}}}
	if err = checkM0SourceRevision(plan); err != nil {
		t.Fatalf("fresh coverage refused: %v", err)
	}
	plan.Maintenance.Sources[0].PreconditionDigest = m0Hash([]string{historical, source.Identity, "namespace", "/project", source.LogicalDigest})
	err = checkM0SourceRevision(plan)
	var refusal *sqliteguard.MaintenanceError
	if !errors.As(err, &refusal) || refusal.Reason != "source_drift" || refusal.SessionID != "retained-session" {
		t.Fatalf("old coverage admitted: %v", err)
	}
}

// Isolate physical-image set validation: all six images must pass before the
// independent missing-proof check (slot 0, rather than image-set slot -1).
func TestM0NativeOwnerImageSet(t *testing.T) {
	state := sqliteguard.State{Epoch: 1, Plan: sqliteguard.Plan{ID: "plan", Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{Plan: public.MaintenancePlanRef{ManifestDigest: public.MaintenanceBytesDigest(nil)}}}}}
	inputs := []public.MaintenanceExport{}
	for i := 0; i < 3; i++ {
		for _, role := range []string{"native-history", "provider"} {
			identity := fmt.Sprintf("%s-%d", role, i)
			target := public.MaintenanceTarget{OwnerID: role, StoreID: identity, Root: fmt.Sprintf("/project/%d", i)}
			state.Plan.Maintenance.Targets = append(state.Plan.Maintenance.Targets, target)
			kinds := []string{"provider"}
			if role == "native-history" {
				kinds = []string{"history", "admission", "adhoc"}
			}
			for _, kind := range kinds {
				state.Plan.Maintenance.Sources = append(state.Plan.Maintenance.Sources, public.MaintenanceSource{SourceID: kind + ":" + identity, OwnerID: role, StoreID: identity, Root: target.Root, Identity: identity})
			}
			kind := kinds[0]
			image := public.MaintenanceExport{Issuer: target, SourceID: kind + ":" + identity, SourceIdentity: identity, PlanID: "plan", ManifestDigest: state.Plan.Maintenance.Session.Plan.ManifestDigest, ArtifactID: "image:" + identity, ArtifactDigest: public.MaintenanceBytesDigest(nil), Kind: "snapshot", Complete: true, Payload: public.MaintenancePayload{Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
			image.SnapshotID = m0View(image.SourceID, "image", m0ImageForExport(image))
			inputs = append(inputs, image)
		}
	}
	err := validateM0NativeInputs(state, inputs)
	var cause *maintenance.M0VectorError
	if !errors.Is(err, sqliteguard.ErrConflict) || !errors.As(err, &cause) || cause.Reason != "owner_missing" || cause.Slot != 0 {
		t.Fatalf("six physical image slots did not reach proof validation: %v", err)
	}
}

// These are post-decoder binding fixtures. They are not native issuance proof.
func vectorWitnessFixture(t *testing.T) (sqliteguard.State, public.MaintenanceExport, public.MaintenanceExport, []public.MaintenanceResult, public.MaintenancePayload) {
	t.Helper()
	digest := public.MaintenanceBytesDigest([]byte("witness-schema"))
	session := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: "source", Root: "/issuer"}, Plan: public.MaintenancePlanRef{PlanID: "plan", ManifestDigest: digest, Digest: digest}, SessionID: "session", PrincipalID: "operator", Epoch: "2"}
	rows := maintenance.SourceRows{Version: 1, SourceID: "adhoc:source", SchemaDigest: digest, RecordFormats: []string{"witness", "inspection"}, RecordIDs: []string{"witness", "inspection"}, Ordinals: []uint64{0, 1}, Records: [][]byte{[]byte(`{}`), []byte(`proof`)}}
	original, err := maintenance.EncodeSourceRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	query, err := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: rows.SourceID, Representation: "image"})
	if err != nil {
		t.Fatal(err)
	}
	source := public.MaintenanceSource{SourceID: rows.SourceID, OwnerID: "native-history", StoreID: "source", Root: "/issuer", Identity: "source", SchemaDigest: digest, LogicalDigest: digest, ExportDigest: m0Hash(rows), SnapshotRequest: query}
	source.Payload, err = maintenance.EncodeSourceRows(maintenance.SourceRows{Version: 1, SourceID: source.SourceID, SchemaDigest: digest, RecordFormats: []string{"sha256", "sha256", "decimal"}, RecordIDs: []string{"inspection", "content", "size"}, Ordinals: []uint64{0, 1, 2}, Records: [][]byte{[]byte(digest), []byte(original.Digest), []byte(strconv.Itoa(len(original.Data)))}})
	if err != nil {
		t.Fatal(err)
	}
	head := public.MaintenanceCheckpoint{Target: session.Target, Plan: session.Plan, SourceID: source.SourceID, SourceIdentity: source.Identity, SourceDigest: digest, SchemaDigest: digest, ExportDigest: source.ExportDigest, CauseReceiptID: "receipt:begin"}
	head.Digest, err = public.MaintenanceCheckpointDigest(head)
	if err != nil {
		t.Fatal(err)
	}
	parent := public.MaintenanceExport{Issuer: session.Target, SourceID: "history:source", SourceIdentity: "source", ArtifactID: "image", ArtifactDigest: digest}
	input := public.MaintenanceExport{Issuer: session.Target, SourceID: source.SourceID, SourceIdentity: source.Identity, ManifestDigest: digest, ArtifactID: "witness", ArtifactDigest: original.Digest, Checkpoint: head}
	input.DatasetDigest = m0Hash([]any{parent, source.SourceID, input.ArtifactID, original.Digest, uint64(len(original.Data)), head})
	operation := "m0ws:" + m0Hash([]string{session.SessionID, session.Plan.PlanID, input.ManifestDigest, source.SourceID})
	artifact := public.MaintenanceArtifact{ArtifactID: input.ArtifactID, SourceID: source.SourceID, SourceIdentity: source.Identity, ContentDigest: original.Digest, Format: maintenance.SourceRowsFormat, SchemaDigest: digest, LogicalDigest: digest, SizeBytes: uint64(len(original.Data)), Data: original.Data, Complete: true}

	request := public.MaintenanceRequest{Version: 1, Session: session, OperationID: operation, ArtifactID: artifact.ArtifactID, MaxBytes: 16384, Payload: query}
	command, err := public.MaintenanceRequestDigest(public.MethodMaintenanceSnapshot, request)
	if err != nil {
		t.Fatal(err)
	}
	receipt := public.MaintenanceReceipt{ReceiptID: "receipt:witness", OperationID: operation, CommandDigest: command, Epoch: "1", AcknowledgedAt: timefmt.Format(time.Unix(1700000000, 0)), PayloadDigest: query.Digest, BeforeCheckpoints: []public.MaintenanceCheckpoint{head}, AfterCheckpoints: []public.MaintenanceCheckpoint{head}}
	exported := input
	exported.PlanID = "plan"
	exported.SnapshotID = "witness"
	exported.Kind = "snapshot"
	exported.Complete = true
	exported.Payload = query
	response := public.MaintenanceResult{Version: 1, Session: session, Phase: "maintenance", Sources: []public.MaintenanceSource{}, Artifacts: []public.MaintenanceArtifact{artifact}, Receipts: []public.MaintenanceReceipt{receipt}, Checkpoints: []public.MaintenanceCheckpoint{head}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Exports: []public.MaintenanceExport{exported}, Payload: query, SnapshotID: "witness"}
	response.Receipts[0].ResultDigest, err = public.MaintenanceResultDigest(public.MethodMaintenanceSnapshot, response)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := public.EncodeMaintenanceResult(public.MethodMaintenanceSnapshot, response)
	if err != nil {
		t.Fatal(err)
	}
	response, err = public.DecodeMaintenanceResponse(public.MethodMaintenanceSnapshot, request, raw)
	if err != nil {
		t.Fatal(err)
	}

	frozen := session
	frozen.Epoch = "0"
	state := sqliteguard.State{Epoch: 2, Plan: sqliteguard.Plan{ID: "plan", Maintenance: &public.MaintenanceRequest{Session: frozen, Sources: []public.MaintenanceSource{source}}}}
	return state, input, parent, []public.MaintenanceResult{response}, original
}
func TestM0NativeIssuerVector(t *testing.T) {
	state, input, parent, responses, original := vectorWitnessFixture(t)
	if err := validateM0WitnessBindings(state, input, parent, responses, original); err != nil {
		t.Fatal("valid issuer basis refused", err)
	}
	responses[0].Session.Epoch = "1"
	err := validateM0WitnessBindings(state, input, parent, responses, original)
	var cause *maintenance.M0VectorError
	if !errors.As(err, &cause) || cause.Reason != "epoch_mismatch" {
		t.Fatalf("issuer epoch binding lost: %v", err)
	}
}

func TestM0NativeWitnessOperation(t *testing.T) {
	state, input, parent, responses, original := vectorWitnessFixture(t)
	if err := validateM0WitnessBindings(state, input, parent, responses, original); err != nil {
		t.Fatal(err)
	}
	responses[0].Receipts[0].OperationID = "wrong-operation"
	if err := validateM0WitnessBindings(state, input, parent, responses, original); err == nil {
		t.Fatal("native witness operation binding lost")
	}
}

// Progress carries no request Payload (maintenance_session_codec.go:41-42).
// Exercise the real response codec; a request-copy must not become a receipt.
func TestM0NativeProgressResponsePayload(t *testing.T) {
	digest := public.MaintenanceBytesDigest(nil)
	session := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: "fixture", Root: "/fixture"}, Plan: public.MaintenancePlanRef{PlanID: "plan", ManifestDigest: digest, Digest: digest}, SessionID: "session", PrincipalID: "operator", Epoch: "1"}
	state := sqliteguard.State{Phase: "maintenance", Epoch: 1}
	head := public.MaintenanceCheckpoint{Target: session.Target, Plan: session.Plan, SourceID: "history:fixture", SourceIdentity: "fixture", SourceDigest: digest, SchemaDigest: digest, ExportDigest: digest, CauseReceiptID: "receipt:begin"}
	var err error
	head.Digest, err = public.MaintenanceCheckpointDigest(head)
	if err != nil {
		t.Fatal(err)
	}
	request := public.MaintenanceRequest{Version: 1, Session: session, OperationID: "prepare-evidence", Mode: "prepare", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{}}
	if _, err := public.EncodeMaintenanceParams(public.MethodMaintenanceProgress, request); err != nil {
		t.Fatal("invalid Progress fixture", err)
	}
	result := m0Empty(request, state)
	receipt := public.MaintenanceReceipt{ReceiptID: "receipt:prepare", OperationID: request.OperationID, Epoch: session.Epoch, AcknowledgedAt: timefmt.Format(time.Unix(1700000000, 0)), BeforeCheckpoints: []public.MaintenanceCheckpoint{head}, AfterCheckpoints: []public.MaintenanceCheckpoint{head}}
	receipt.CommandDigest, err = public.MaintenanceRequestDigest(public.MethodMaintenanceProgress, request)
	if err != nil {
		t.Fatal(err)
	}
	receipt.PayloadDigest = result.Payload.Digest
	result.Receipts = []public.MaintenanceReceipt{receipt}
	result.Checkpoints = receipt.AfterCheckpoints
	result.Receipts[0].ResultDigest, err = public.MaintenanceResultDigest(public.MethodMaintenanceProgress, result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = public.EncodeMaintenanceResult(public.MethodMaintenanceProgress, result); err != nil {
		t.Fatalf("Progress response codec refused: %v", err)
	}
	if len(result.Payload.Data) != 0 || result.Payload.Data == nil || result.Payload.Digest != public.MaintenanceBytesDigest(nil) {
		t.Fatal("Progress response is not explicit empty payload")
	}
	// Deliberately nonempty bytes with the mandated empty digest must be refused
	// by the production codec, not merely by this fixture's emptiness assertion.
	result.Payload.Data = []byte("nonempty")
	if _, err = public.EncodeMaintenanceResult(public.MethodMaintenanceProgress, result); err == nil || !strings.Contains(err.Error(), "maintenance_shape") {
		t.Fatalf("nonempty Progress payload escaped codec: %v", err)
	}
}

// This is a metadata/control comparison unit, not a complete M0 Begin or census
// claim. Both reads use the real owner and a native query-only SQLite connection.
func TestM0NativeProofImageControl(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	digest := public.MaintenanceBytesDigest(nil)
	session := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: "source", Root: root}, Plan: public.MaintenancePlanRef{PlanID: "metadata-image", ManifestDigest: digest, Digest: digest}, SessionID: "image-session", PrincipalID: "operator", Epoch: "0"}
	plan := sqliteguard.Plan{ID: "metadata-image", SourceFingerprint: digest, ProviderNamespace: "provider", RepoRoot: root, Mappings: []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}, Maintenance: &public.MaintenanceRequest{Version: 1, Session: session}}
	plan.MappingDigest, err = sqliteguard.MappingDigest(plan.Mappings)
	if err != nil {
		t.Fatal(err)
	}
	owner := store.MigrationOwner()
	if _, err = owner.Begin(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	state, err := owner.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	image, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := image.Close(); err != nil {
			t.Error(err)
		}
	}()
	c, err := image.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err = checkM0ProofImage(t.Context(), c, owner, state); err != nil {
		t.Fatal("matching native proof image refused", err)
	}
	state.Epoch++
	err = checkM0ProofImage(t.Context(), c, owner, state)
	var cause *maintenance.M0VectorError
	if !errors.Is(err, sqliteguard.ErrConflict) || !errors.As(err, &cause) || cause.Reason != "image_epoch" {
		t.Fatal("stale native proof image admitted", err)
	}
}
