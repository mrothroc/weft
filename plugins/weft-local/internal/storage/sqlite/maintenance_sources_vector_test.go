package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0ProviderOwnSourceSet(t *testing.T) {
	own := public.MaintenanceTarget{OwnerID: "provider", StoreID: "shared", Root: "/local"}
	local := public.MaintenanceSource{SourceID: "provider:a", OwnerID: "provider", StoreID: "shared", Root: "/local", Identity: "a"}
	foreign := public.MaintenanceSource{SourceID: "provider:b", OwnerID: "provider", StoreID: "shared", Root: "/foreign", Identity: "b"}
	for _, sources := range [][]public.MaintenanceSource{{local, foreign}, {foreign, local}} {
		state := sqliteguard.State{Plan: sqliteguard.Plan{ProviderNamespace: "shared", RepoRoot: "/local", Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{Target: own}, Sources: sources}}}
		got, err := providerM0OwnSource(state)
		if err != nil || got.SourceID != local.SourceID {
			t.Fatalf("provider selected foreign source: %s %v", got.SourceID, err)
		}
	}
}

// Frozen coverage fixture from H-B c6311bb3a, derived from its actual ordered
// production coverage records. This is a direct revision-comparison control.
func TestM0ProviderCoverageRevision(t *testing.T) {
	const historical = "7789171e76aaa6e163dd0b74bcacca9fdb295de562ce5b55cbdfd6b485010f35"
	source := public.MaintenanceSource{SourceID: "provider:a", OwnerID: "provider", StoreID: "namespace", Root: "/project", Identity: "a", LogicalDigest: "observed"}
	current, err := m0ProviderPrecondition(source.Identity, "namespace", "/project", source.LogicalDigest)
	if err != nil {
		t.Fatal(err)
	}
	source.PreconditionDigest = current
	plan := sqliteguard.Plan{ProviderNamespace: "namespace", RepoRoot: "/project", Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider", StoreID: "namespace", Root: "/project"}, SessionID: "retained-session"}, Sources: []public.MaintenanceSource{source}}}
	if err = checkM0ProviderRevision(plan); err != nil {
		t.Fatalf("fresh coverage refused: %v", err)
	}
	plan.Maintenance.Sources[0].PreconditionDigest = providerM0Hash([]string{historical, source.Identity, "namespace", "/project", source.LogicalDigest})
	err = checkM0ProviderRevision(plan)
	var refusal *sqliteguard.MaintenanceError
	if !errors.As(err, &refusal) || refusal.Reason != "source_drift" || refusal.SessionID != "retained-session" {
		t.Fatalf("old coverage admitted: %v", err)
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
	source := public.MaintenanceSource{SourceID: rows.SourceID, OwnerID: "native-history", StoreID: "source", Root: "/issuer", Identity: "source", SchemaDigest: digest, LogicalDigest: digest, ExportDigest: providerM0Hash(rows), SnapshotRequest: query}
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
	input.DatasetDigest = providerM0Hash([]any{parent, source.SourceID, input.ArtifactID, original.Digest, uint64(len(original.Data)), head})
	operation := "m0ws:" + providerM0Hash([]string{session.SessionID, session.Plan.PlanID, input.ManifestDigest, source.SourceID})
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
func TestM0ProviderIssuerVector(t *testing.T) {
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

// A foreign registered source is backup evidence, never a local mapping permit.
func TestM0ProviderForeignEvidence(t *testing.T) {
	record := localMaintenanceRecord{Version: 1, Kind: "intent", SourceIdentity: "foreign", SourceID: "intent:foreign", OriginalFormat: "local-intent-v1"}
	row := localMaintenanceIntentRow{PauseID: "pause", ProjectRoot: "/foreign", PayloadVersion: 1, EventJSON: "{}", CreatedAt: "2026-11-10T00:00:00Z"}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	record.OriginalBytes = raw
	record.OriginalDigest = public.MaintenanceBytesDigest(raw)
	records := []localMaintenanceRecord{record}
	batch := localMaintenanceBatch{Version: 1, SourceIdentity: "foreign", SnapshotID: "snapshot", BatchID: "batch", Records: records, SourceDigest: providerM0Hash(records)}
	payload, err := providerM0Result("source-batch-v1", batch)
	if err != nil {
		t.Fatal(err)
	}
	got, err := providerM0EvidenceBatch(payload, public.MaintenanceSource{Identity: "foreign"})
	if err != nil || got.SourceIdentity != "foreign" {
		t.Fatalf("registered foreign evidence parser refused: %v", err)
	}
	plan := localMaintenancePlan{Version: 2, Mappings: []localMaintenanceMapping{{SourceIdentity: "local"}}}
	if err = plan.ValidateM0Payload(payload); err == nil {
		t.Fatal("foreign evidence gained local mapping authority")
	}
}

// Isolate registry/image validation from independent proof completeness.
func TestM0ProviderForeignImageSet(t *testing.T) {
	state := sqliteguard.State{Epoch: 1, Plan: sqliteguard.Plan{ID: "plan", ProviderNamespace: "provider-0", RepoRoot: "/project/0", Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider", StoreID: "provider-0", Root: "/project/0"}, Plan: public.MaintenancePlanRef{ManifestDigest: public.MaintenanceBytesDigest(nil)}}}}}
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
			sourceID := kinds[0] + ":" + identity
			image := public.MaintenanceExport{Issuer: target, SourceID: sourceID, SourceIdentity: identity, PlanID: "plan", ManifestDigest: state.Plan.Maintenance.Session.Plan.ManifestDigest, ArtifactID: "image:" + identity, ArtifactDigest: public.MaintenanceBytesDigest(nil), Kind: "snapshot", Complete: true, Payload: public.MaintenancePayload{Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}, Checkpoint: public.MaintenanceCheckpoint{SourceID: sourceID}}
			image.SnapshotID = providerM0View(image.SourceID, "image", providerM0Image(image))
			inputs = append(inputs, image)
		}
	}
	plan := localMaintenancePlan{Version: 2, Mappings: []localMaintenanceMapping{{SourceIdentity: "provider-0"}}}
	err := validateM0ProviderInputs(plan, state, inputs)
	var cause *maintenance.M0VectorError
	if !errors.Is(err, sqliteguard.ErrConflict) || !errors.As(err, &cause) || cause.Reason != "owner_missing" || cause.Slot != 0 {
		t.Fatalf("foreign registered evidence did not reach proof validation: %v", err)
	}
}

// Historical H-B coverage data is a test fixture, not a runtime catalog. It
// lets the real owner persist its old preconditions before reopening unchanged
// storage under the current revision; no receipt or fingerprint is rewritten.
const historicalProviderCoverageJSON = `[{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"M0ProviderOwner","Platform":"maintenance_sources.go:","DefinitionDigest":"8996d40e66849c51a627fe3d88281d9ca9f6b4d759c2bb67fd11fa426dfaa262","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"M0ProviderSelection","Platform":"maintenance_sources.go:","DefinitionDigest":"76f345114bbd371ff7d54a5f1e041adc21cd7ce8d77373d23f82405c9368e820","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"OpenM0Provider","Platform":"maintenance_sources.go:","DefinitionDigest":"63dd417e59911565aa99f76eaf26e3b43ec4cd883752e67467bfaf8b4f5955a8","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"PreflightM0Provider","Platform":"maintenance_sources.go:","DefinitionDigest":"cfadf9d62bfe0ee02067cea60898f2dbdb73c433b104b479376cea1c4f3ba078","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"localQueryPayload","Platform":"maintenance_sources.go:","DefinitionDigest":"5edf69ba7ad7126de411ba1c154889e84f7971e3f4df89e5e6dd0185b2c19370","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"m0CoverageSite","Platform":"maintenance_sources.go:","DefinitionDigest":"50dec0d104145333496ef0bc0d27f4e4a8c8647f2071be0a1fded98a4e82f89e","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"m0ProviderCoverage","Platform":"maintenance_sources.go:","DefinitionDigest":"1500116a8caa79a518ec4f2033a6c441381420e976913f5bc2bd1d48a5cc8c65","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"m0ProviderCoverageSites","Platform":"maintenance_sources.go:","DefinitionDigest":"1c10828e378e8692822382224e287634b70a44c4f4d09b8216056b3261972a94","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"m0ProviderPath","Platform":"maintenance_sources.go:","DefinitionDigest":"d63e07b62303d69d496b6b085ee49fc5f720319a358dbbf5370d9e1751761897","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"m0ProviderPrecondition","Platform":"maintenance_sources.go:","DefinitionDigest":"978b74cb8995194cfbdf3c1bcaa1c6132cb55b754cd2dfb708fc80584c4d824b","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"openM0ProviderExisting","Platform":"maintenance_sources.go:","DefinitionDigest":"7e4e55889675a7cb7bc80da8f01fbb9d0078b861da956a4cfe448ada2d4a502a","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Clear","Platform":"maintenance_sources.go:","DefinitionDigest":"28df618a66e0beeb4e51d7ced4489745f6d7348576426ac0cf4f5f28fa6e4d64","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Empty","Platform":"maintenance_sources.go:","DefinitionDigest":"d752fcf75b062957132d88c54276a48070b96ee1c19a4956d93284aff03fb1f0","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Export","Platform":"maintenance_sources.go:","DefinitionDigest":"b9fe38481553dc79721fbb3093b616e310daf05fca5a6de436acf55c0af6d54a","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Hash","Platform":"maintenance_sources.go:","DefinitionDigest":"7d35c1394c1fffa25b028a8be7e0984adc8e3980f3c0950ab7df952cb2c7ba2e","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Head","Platform":"maintenance_sources.go:","DefinitionDigest":"5f7852195222b8e2ddbf8e9e3f82a077fd6ec485d42ccceccdf73fa32a3d4de3","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Image","Platform":"maintenance_sources.go:","DefinitionDigest":"8765d26f835c258b98475987df68fbf03e4bd24dcb25946370eb06b1808a887b","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0LoadOperation","Platform":"maintenance_sources.go:","DefinitionDigest":"1b341b8e27dc36be38c4b63bfee28ab028d5e9cd9492bbf8e995763d3a7c6657","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0NeutralPages","Platform":"maintenance_sources.go:","DefinitionDigest":"c42c685a3b390f4f562f8e84a4e30d20acb230c28273bc1f86482ce177e3fc35","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0NeutralRows","Platform":"maintenance_sources.go:","DefinitionDigest":"7adae9e613755cd619dac92b75583ad3c6173cde38429b461b842368138eb1c5","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Operation","Platform":"maintenance_sources.go:","DefinitionDigest":"35fcb9ea3deb6157a109f1b4115f6ffe372c8bade991a0f04d4bb71f556d7e54","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Operations","Platform":"maintenance_sources.go:","DefinitionDigest":"fafb877400752fe00f57eefb16e623830d141496044b9dfe9ee21378dee882b5","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Plan","Platform":"maintenance_sources.go:","DefinitionDigest":"b5bc3c79e64429ba60423a00eb58f3a5b5735f67d32efd7cfd12a7077f19f5c6","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0ProofRows","Platform":"maintenance_sources.go:","DefinitionDigest":"11478768e3465e530279c8006befcd39b0ee7746bd92b7fd03273624da0a23ea","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Records","Platform":"maintenance_sources.go:","DefinitionDigest":"ca939ab8bfbdba471d9d5f03aba8065a9a0b2e7e8530a945eeb3cc333f5b767a","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Result","Platform":"maintenance_sources.go:","DefinitionDigest":"bb940e2dff5a56f5b15d6db50caf60a6b52292d60b0e1b6d8dd9aca9f0f8fdc8","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Rows","Platform":"maintenance_sources.go:","DefinitionDigest":"c95ad9939a035c87cab69de4ee387a4bda678b642768c5c432a1b80b687db279","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Source","Platform":"maintenance_sources.go:","DefinitionDigest":"cca49e9bcb1285ad78373e36df768056cdcc0ffd9b7f31ef9ed37ea9570402c3","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Tables","Platform":"maintenance_sources.go:","DefinitionDigest":"9de68fb72f4ab842f4f89fbb77474b101717825e72525f03e4b2e2d73bb86aab","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0Unsupported","Platform":"maintenance_sources.go:","DefinitionDigest":"cc5a4c062ca47163e445b17438d50e094a07aa91d1077b5c971a2c61e99a1916","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"providerM0View","Platform":"maintenance_sources.go:","DefinitionDigest":"6490173f39106047a33641fedba8f9b8f55586931179dcbda3d0ce149c71aaa2","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"selectM0ProviderPath","Platform":"maintenance_sources.go:","DefinitionDigest":"408e6fee635802c85aa08371052318fb6ca14c502c73a1c710870a353111b5aa","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"validateM0ProviderSelection","Platform":"maintenance_sources.go:","DefinitionDigest":"5c27ea664fb40b8ad7bdd3c9a5e12a2920866799f5fa6ceb45de3576bbf1ceec","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.Close","Platform":"maintenance_sources.go:","DefinitionDigest":"89acbcc342d976aa1b58dcb34697520b2a6a0113493da549ae0d414fe6dc127c","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.Prepare","Platform":"maintenance_sources.go:","DefinitionDigest":"2345364a10e2b006e6bde6d0e1b42580d006ca46ed71382c1e6421d2c99bfcb0","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.ReadM0Views","Platform":"maintenance_sources.go:","DefinitionDigest":"85f2d83c16dcbbbbba04cea2ac9ca17cdc664df509c8d10e024df1dad7d907a6","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.Target","Platform":"maintenance_sources.go:","DefinitionDigest":"f133aa793c168330b299c0256ec8ade9f435d1239bc24305bd8f38470b263563","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.completeM0Config","Platform":"maintenance_sources.go:","DefinitionDigest":"a3832a27435d0195331f7d4e6d790de19989f02eca30664bbaba4691fdf85d45","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.currentM0ProviderSources","Platform":"maintenance_sources.go:","DefinitionDigest":"cb877d2314f12b92197d0346dc577fb7e3019f92c629534fa7b44def2aa3eead","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.loadM0ProviderImage","Platform":"maintenance_sources.go:","DefinitionDigest":"6a919e8553353b93a05758b613a33947f9f6fe214b8e558c5c2edfa5f0e9e947","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.m0Config","Platform":"maintenance_sources.go:","DefinitionDigest":"e5257c87185ebd35f6d5cac8ea039b488b3b1fadb83be07cd2ec4954675cab91","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.operateM0Provider","Platform":"maintenance_sources.go:","DefinitionDigest":"44ea1e2f7a4b0c917e6e7d172497216294b2136ac0d74a62b195c758a721d6d1","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.providerSource","Platform":"maintenance_sources.go:","DefinitionDigest":"2ac2ce04999055dd09098485d62bb70b3e99f3ec3bcdfc3327543587bac47303","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"applyM0ProviderEvidence","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"7ab847b6adab4ab01c3194085f929c2f9f6269c444d3dbf739bc8d1bc2f30aeb","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"decodeM0WitnessTransport","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"cf62638a9c0796c2370924975e5ee5d0de7c04828e823c7b24098f6a0662ef9c","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"prepareM0ProviderCommand","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"81ba78f1489e23e1f714b7ff113ce2c37d5ecbd7d2f5e45deaf1f4aa70dde1da","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"providerM0CompleteVersion","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"d7d9734e3689cadafc75aa0947abb524d38135b9703b12b966d849e7bb06e7b9","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"providerM0Read","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"76aaa725c24f36bb2b8e18a5c43c1356ba88c4bffa5bc3a7625ec58c363cd4ea","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"validateM0ProviderInputs","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"922cc9135ad9351cc896b393f97e40c4b9461f31289cef60ca454d785f7cc1ca","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"validateM0WitnessBindings","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"58558cde46331fa08bfdbaeed8db823ce211aa003f45aecaf9df0d1df1e8507d","ProofRevision":"provider-m0-existing-session-v1"},{"Class":"E29","Path":"plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go","Symbol":"{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.stageM0Provider","Platform":"maintenance_sources_complete.go:","DefinitionDigest":"dfb53e2c67f6ac8db3eb8727b5bf972d4ac0ae508654a6b500f007f013c48ea2","ProofRevision":"provider-m0-existing-session-v1"}]`

func TestM0ProviderRetainedHBSession(t *testing.T) {
	saved := m0ProviderCoverageSites
	var historical []m0CoverageSite
	if err := json.Unmarshal([]byte(historicalProviderCoverageJSON), &historical); err != nil {
		t.Fatal(err)
	}
	m0ProviderCoverageSites = historical
	t.Cleanup(func() { m0ProviderCoverageSites = saved })
	f := newM0ProviderFixture(t)
	old, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	request := f.request(t)
	prepared, err := old.Prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	request.Payload = prepared.Payload
	request.Session.Plan.Digest = prepared.Payload.Digest
	request.Sources = prepared.Sources
	request.Targets = []public.MaintenanceTarget{request.Session.Target}
	request.Session.Plan.ManifestDigest, err = public.MaintenanceManifestDigest(request.Session.Plan.PlanID, request.Sources, request.Targets)
	if err != nil {
		t.Fatal(err)
	}
	request.Prepare = false
	request.Limit = 0
	request.OperationID = "retained-hb-begin"
	local, err := decodeLocalMaintenancePlan(request.Payload, true)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := providerM0Plan(local, f.selected)
	if err != nil {
		t.Fatal(err)
	}
	session, err := old.BeginMaintenanceSession(t.Context(), plan, request)
	if err != nil {
		t.Fatal(err)
	}
	begin, err := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(begin.Checkpoints) != 1 || begin.Checkpoints[0].Sequence != 0 {
		t.Fatal("retained H-B fixture was not sequence zero")
	}
	snapshotRequest := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "retained-hb-image", Payload: prepared.Sources[0].SnapshotRequest, MaxBytes: 1024}
	if err = old.PreflightMaintenance(public.MethodMaintenanceSnapshot, snapshotRequest); err != nil {
		t.Fatal(err)
	}
	snapshot, err := session.Execute(t.Context(), public.MethodMaintenanceSnapshot, snapshotRequest)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Artifacts) != 1 {
		t.Fatal("retained H-B artifact was not created")
	}
	before, err := old.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var encoded []byte
	step := "maintenance:artifact:" + public.MaintenanceBytesDigest([]byte(snapshotRequest.OperationID))
	if err = old.store.db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), "SELECT original FROM decision_migration_receipts WHERE migration_id=? AND step_id=?", plan.ID, step).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	var artifact sqliteguard.SnapshotArtifact
	if err = json.Unmarshal(encoded, &artifact); err != nil {
		t.Fatal(err)
	}
	bytesBefore, err := os.ReadFile(artifact.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	m0ProviderCoverageSites = saved
	current, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := current.Close(); e != nil {
			t.Error(e)
		}
	}()
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "retained-hb-resume", Payload: prepared.Payload}
	_, err = current.ResumeSession(t.Context(), resume)
	requireRetainedRevisionRefusal(t, err)
	snapshotRequest.ArtifactID = snapshot.Artifacts[0].ArtifactID
	_, err = current.ReadRetainedArtifact(t.Context(), snapshotRequest)
	requireRetainedRevisionRefusal(t, err)
	stateRequest := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: request.OperationID, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 64, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
	history, err := current.ReadSession(t.Context(), stateRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(history.Receipts, begin.Receipts) || !reflect.DeepEqual(history.Payload, begin.Payload) {
		t.Fatal("retained H-B original Begin changed")
	}
	stateRequest.OperationID = snapshotRequest.OperationID
	history, err = current.ReadSession(t.Context(), stateRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(history.Artifacts, snapshot.Artifacts) || !reflect.DeepEqual(history.Receipts, snapshot.Receipts) {
		t.Fatal("retained H-B snapshot metadata changed")
	}
	after, err := current.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bytesAfter, err := os.ReadFile(artifact.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) || sha256.Sum256(bytesBefore) != sha256.Sum256(bytesAfter) {
		t.Fatal("retained H-B revision rewrote frozen state or artifact bytes")
	}
	t.Log("REACHED: real sequence-zero H-B session refuses current effects; original metadata and immutable artifact survive")
}
func requireRetainedRevisionRefusal(t *testing.T, err error) {
	t.Helper()
	var refusal *sqliteguard.MaintenanceError
	var detail *maintenance.M0VectorError
	if !errors.As(err, &refusal) || refusal.Reason != "source_drift" || !errors.As(err, &detail) || detail.Reason != "profile_revision" {
		t.Fatalf("retained revision cause lost: %v", err)
	}
}

// Progress carries no request Payload (maintenance_session_codec.go:41-42).
// Exercise the real response codec; a request-copy must not become a receipt.
func TestM0ProviderProgressResponsePayload(t *testing.T) {
	digest := public.MaintenanceBytesDigest(nil)
	session := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider", StoreID: "fixture", Root: "/fixture"}, Plan: public.MaintenancePlanRef{PlanID: "plan", ManifestDigest: digest, Digest: digest}, SessionID: "session", PrincipalID: "operator", Epoch: "1"}
	state := sqliteguard.State{Phase: "maintenance", Epoch: 1}
	head := public.MaintenanceCheckpoint{Target: session.Target, Plan: session.Plan, SourceID: "provider:fixture", SourceIdentity: "fixture", SourceDigest: digest, SchemaDigest: digest, ExportDigest: digest, CauseReceiptID: "receipt:begin"}
	var err error
	head.Digest, err = public.MaintenanceCheckpointDigest(head)
	if err != nil {
		t.Fatal(err)
	}
	request := public.MaintenanceRequest{Version: 1, Session: session, OperationID: "prepare-evidence", Mode: "prepare", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{}}
	if _, err := public.EncodeMaintenanceParams(public.MethodMaintenanceProgress, request); err != nil {
		t.Fatal("invalid Progress fixture", err)
	}
	result := providerM0Empty(request, state)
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

func TestM0ProviderWitnessBasis(t *testing.T) {
	state, _, _, responses, _ := vectorWitnessFixture(t)
	receiver := state.Plan.Maintenance.Session
	receiver.Target = public.MaintenanceTarget{OwnerID: "provider", StoreID: "receiver", Root: "/receiver"}
	receiver.Plan.Digest = public.MaintenanceBytesDigest([]byte("receiver plan"))
	state.Plan.Maintenance.Session = receiver
	state.Epoch = 7
	issuer := responses[0].Session
	basis, err := providerM0WitnessBasis(state, maintenance.M0EpochSlot{Session: issuer})
	if err != nil {
		t.Fatal(err)
	}
	if basis.Plan.Maintenance.Session.Target != issuer.Target {
		t.Fatal("provider witness basis used receiver target")
	}
	if basis.Plan.Maintenance.Session.Plan != issuer.Plan {
		t.Fatal("provider witness basis used receiver plan")
	}
	if basis.Epoch != 2 || basis.Plan.Maintenance.Session.Epoch != "2" {
		t.Fatal("provider witness basis used receiver epoch")
	}
	if state.Plan.Maintenance.Session != receiver || state.Epoch != 7 {
		t.Fatal("provider witness basis mutated receiver")
	}
}

// These fixtures use real provider preparation/Begin and the same owner methods
// as P09.Call; no census, synthetic receipts or destination mapping is injected.
func vectorProviderOwners(t *testing.T, count int) ([]*M0ProviderOwner, []public.MaintenanceRequest, []public.MaintenanceResult) {
	t.Helper()
	owners := []*M0ProviderOwner{}
	requests := []public.MaintenanceRequest{}
	results := []public.MaintenanceResult{}
	sources := []public.MaintenanceSource{}
	targets := []public.MaintenanceTarget{}
	for i := 0; i < count; i++ {
		f := newM0ProviderFixture(t)
		owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := owner.Close(); err != nil {
				t.Error(err)
			}
		})
		request := f.request(t)
		prepared, err := owner.Prepare(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		request.Payload = prepared.Payload
		request.Session.Plan.Digest = prepared.Payload.Digest
		sources = append(sources, prepared.Sources...)
		targets = append(targets, request.Session.Target)
		owners = append(owners, owner)
		requests = append(requests, request)
	}
	manifest, err := public.MaintenanceManifestDigest("provider-plan", sources, targets)
	if err != nil {
		t.Fatal(err)
	}
	for i := range requests {
		requests[i].Sources = append([]public.MaintenanceSource{}, sources...)
		requests[i].Targets = append([]public.MaintenanceTarget{}, targets...)
		requests[i].Session.Plan.ManifestDigest = manifest
		requests[i].Prepare = false
		requests[i].Limit = 0
		requests[i].OperationID = "vector-begin"
	}
	if err = maintenance.CheckM0BeginRegistries(requests); err != nil {
		t.Fatal(err)
	}
	for i, owner := range owners {
		result, err := vectorProviderEndpoint{owner, requests[i]}.Call(t.Context(), public.MethodMaintenanceSessionBegin, requests[i])
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, result)
	}
	return owners, requests, results
}

type vectorProviderEndpoint struct {
	owner *M0ProviderOwner
	begin public.MaintenanceRequest
}

func (p vectorProviderEndpoint) Preflight(method string, r public.MaintenanceRequest) error {
	return p.owner.PreflightMaintenance(method, r)
}
func (p vectorProviderEndpoint) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	return p.owner.Target(ctx)
}
func (p vectorProviderEndpoint) Call(ctx context.Context, method string, r public.MaintenanceRequest) (public.MaintenanceResult, error) {
	if err := p.Preflight(method, r); err != nil {
		return public.MaintenanceResult{}, err
	}
	s := p.owner.selected
	return callHandoffDirectProvider(ctx, p.owner, handoffProviderSelection{DBPath: s.DBPath, ProjectRoot: s.ProjectRoot, Namespace: s.Namespace, Plan: p.begin.Payload}, method, r)
}
func TestM0ProviderCommandSourceAndInputBinding(t *testing.T) {
	assertVectorCommandSource(t)
	owners, requests, begins := vectorProviderOwners(t, 3)
	registry, err := maintenance.BuildM0OwnerRegistry(requests[0].Sources, requests[0].Targets)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []public.MaintenanceExport{}
	indices := map[public.MaintenanceTarget]int{}
	for i, r := range requests {
		indices[r.Session.Target] = i
	}
	for _, slot := range registry.Owners() {
		i := indices[slot.Target]
		inputs = append(inputs, handoffExportAll(t, vectorProviderEndpoint{owners[i], requests[i]}, begins[i])...)
	}
	// The last receiver differs from the first input, making a first-input fault
	// observable in the actual issued command without a foreign mapping shortcut.
	slot := registry.Owners()[2]
	i := indices[slot.Target]
	owner := owners[i]
	state, err := owner.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	request := public.MaintenanceRequest{Version: 1, Session: begins[i].Session, OperationID: "vector-prepare", Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
	result, err := vectorProviderEndpoint{owner, requests[i]}.Call(t.Context(), public.MethodMaintenanceProgress, request)
	if err != nil {
		t.Fatal("complete multi-provider command refused", err)
	}
	if len(result.Commands) != 1 {
		t.Fatal("multi-provider command missing")
	}
	command := result.Commands[0]
	var step localMaintenanceStep
	if err = decodeLocalMaintenanceObject(command.Payload.Data, &step); err != nil {
		t.Fatal(err)
	}
	local, err := providerM0OwnSource(state)
	if err != nil {
		t.Fatal(err)
	}
	if inputs[0].SourceIdentity == local.Identity {
		t.Fatal("command-source fixture failed to put a foreign input first")
	}
	if step.SourceIdentity != local.Identity {
		t.Fatal("prepared command selected first foreign input")
	}
	ids := []string{}
	for _, input := range inputs {
		ids = append(ids, input.SourceID+":"+input.SnapshotID)
	}
	if command.InputDigest != providerM0Hash(inputs) || !reflect.DeepEqual(command.InputExportIDs, ids) {
		t.Fatal("prepared command lost original input order binding")
	}
	// An otherwise complete second request omits exactly one physical slot.
	missing := []public.MaintenanceExport{}
	for _, input := range inputs {
		if input.SourceIdentity != registry.Owners()[1].Key.AttachmentIdentity {
			missing = append(missing, input)
		}
	}
	var before, after int
	readctx := sqliteguard.OwnerReadContext(t.Context())
	if err = owner.store.db.QueryRowContext(readctx, "SELECT count(*) FROM decision_migration_receipts").Scan(&before); err != nil {
		t.Fatal(err)
	}
	request.OperationID = "vector-missing-owner"
	request.Inputs = missing
	_, err = vectorProviderEndpoint{owner, requests[i]}.Call(t.Context(), public.MethodMaintenanceProgress, request)
	var cause *maintenance.M0VectorError
	if !errors.Is(err, sqliteguard.ErrConflict) || !errors.As(err, &cause) || cause.Reason != "owner_missing" {
		t.Fatal("missing owner lost direct refusal", err)
	}
	if err = owner.store.db.QueryRowContext(readctx, "SELECT count(*) FROM decision_migration_receipts").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("refused vector retained command or checkpoint")
	}
	t.Log("REACHED: real N-provider command uses own source, binds original ordered inputs, and refuses missing owner without persistence")
}
func TestM0ProviderProofImageAndDiscovery(t *testing.T) {
	owners, requests, begins := vectorProviderOwners(t, 1)
	owner := owners[0]
	request := requests[0]
	endpoint := vectorProviderEndpoint{owner, request}
	source := request.Sources[0]
	snap := public.MaintenanceRequest{Version: 1, Session: begins[0].Session, OperationID: "proof-image-old", Payload: source.SnapshotRequest, MaxBytes: 1024}
	old, err := endpoint.Call(t.Context(), public.MethodMaintenanceSnapshot, snap)
	if err != nil {
		t.Fatal(err)
	}
	resume := public.MaintenanceRequest{Version: 1, Session: begins[0].Session, OperationID: "proof-resume", Payload: request.Payload}
	resumed, err := endpoint.Call(t.Context(), public.MethodMaintenanceSessionResume, resume)
	if err != nil {
		t.Fatal(err)
	}
	current, err := owner.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	oldImage := providerM0Image(old.Exports[0])
	oldData := providerM0View(source.SourceID, "data", oldImage)
	oldProof := providerM0View(source.SourceID, "session-proof", oldImage)
	artifactPath := func(operation string) string {
		var raw []byte
		key := "maintenance:artifact:" + public.MaintenanceBytesDigest([]byte(operation))
		if err := owner.store.db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), "SELECT original FROM decision_migration_receipts WHERE step_id=?", key).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var a sqliteguard.SnapshotArtifact
		if err := json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}
		return a.Path
	}
	err = providerM0Read(t.Context(), artifactPath(snap.OperationID), func(c *sql.Conn) error { return checkM0ProviderProofImage(t.Context(), c, owner.Owner, current) })
	var cause *maintenance.M0VectorError
	if !errors.As(err, &cause) || cause.Reason != "image_epoch" {
		t.Fatal("old proof image admitted", err)
	}
	// Discovery observation is independent of the Inventory check above.
	seen := map[string]bool{}
	q := handoffState(resumed.Session, "")
	for {
		r, e := owner.ReadM0Views(t.Context(), q)
		if e != nil {
			t.Fatal(e)
		}
		if len(r.Sources) > 0 {
			seen[r.SnapshotID] = true
		}
		if r.NextCursor == "" {
			break
		}
		q.Cursor = r.NextCursor
	}
	if !seen[oldData] || seen[oldProof] {
		t.Fatal("proof discovery advertised stale proof or lost retained data")
	}
	proofQuery, err := localQueryPayload(localMaintenanceQuery{Version: 1, Query: "source-rows", SourceIdentity: source.Identity, Selection: "session-proof"})
	if err != nil {
		t.Fatal(err)
	}
	inventory := public.MaintenanceRequest{Version: 1, Session: resumed.Session, Payload: proofQuery, SnapshotID: oldProof, Limit: 64}
	_, err = owner.ReadInventory(t.Context(), inventory)
	if !errors.As(err, &cause) || cause.Reason != "image_epoch" {
		t.Fatal("stale proof selector escaped independent image check", err)
	}
	inventory.Payload = source.InventoryRequest
	inventory.SnapshotID = oldData
	if _, err = owner.ReadInventory(t.Context(), inventory); err != nil {
		t.Fatal("retained old data refused", err)
	}
	snap.Session = resumed.Session
	snap.OperationID = "proof-image-current"
	fresh, err := endpoint.Call(t.Context(), public.MethodMaintenanceSnapshot, snap)
	if err != nil {
		t.Fatal(err)
	}
	err = providerM0Read(t.Context(), artifactPath(snap.OperationID), func(c *sql.Conn) error { return checkM0ProviderProofImage(t.Context(), c, owner.Owner, current) })
	if err != nil {
		t.Fatal("current proof image refused", err)
	}
	inventory.Payload = proofQuery
	inventory.SnapshotID = providerM0View(source.SourceID, "session-proof", providerM0Image(fresh.Exports[0]))
	if _, err = owner.ReadInventory(t.Context(), inventory); err != nil {
		t.Fatal("current issued proof refused", err)
	}
	t.Log("REACHED: real Resume rejects stale proof image, retains old data and issues current proof")
}

// Observe the actual constructor before any mapping validator can mask a
// wrong-source fault. The same test then inspects a real issued N-owner command.
func assertVectorCommandSource(t *testing.T) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("provider source location unavailable")
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(file), "maintenance_sources_complete.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	observed := 0
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "prepareM0ProviderCommand" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			name, ok := literal.Type.(*ast.Ident)
			if !ok || name.Name != "localMaintenanceStep" {
				return true
			}
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := field.Key.(*ast.Ident)
				if !ok || key.Name != "SourceIdentity" {
					continue
				}
				value, ok := field.Value.(*ast.SelectorExpr)
				if !ok {
					t.Fatal("prepared command selected first foreign input")
				}
				owner, ok := value.X.(*ast.Ident)
				if !ok || owner.Name != "own" || value.Sel.Name != "Identity" {
					t.Fatal("prepared command selected first foreign input")
				}
				observed++
			}
			return true
		})
	}
	if observed != 1 {
		t.Fatal("prepared command source constructor not observed")
	}
}
