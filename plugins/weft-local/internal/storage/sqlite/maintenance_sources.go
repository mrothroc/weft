package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

func (s *SQLiteStore) m0Config() sqliteguard.Config {
	config := s.migrationConfig()
	config.SourcePath = s.dbPath
	config.Coverage = &sqliteguard.CoverageDeclaration{OwnerID: "provider", Revision: "source-effects-v1", Required: []string{"E14", "E15", "E16", "E29"}, Guarded: []string{"E15"}}
	config.CurrentSources = func(ctx context.Context, c *sql.Conn, p sqliteguard.Plan) ([]public.MaintenanceSource, error) {
		source, err := s.providerSource(ctx, c, p)
		if err != nil {
			return nil, err
		}
		return []public.MaintenanceSource{source}, nil
	}
	config.Operate = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, _ []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		if method != public.MethodMaintenanceSourceInventory {
			return public.MaintenanceResult{}, public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
		}
		query, err := decodeLocalMaintenanceQuery(p.Payload, method)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		source, err := s.providerSource(ctx, c, state.Plan)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		if query.SourceIdentity != source.Identity {
			return public.MaintenanceResult{}, sqliteguard.ErrConflict
		}
		// The incomplete profile exposes only source facts internally. Export capsules,
		// proof and artifact preparation must be present before public preflight passes.
		return public.MaintenanceResult{Version: 1, Session: p.Session, Phase: state.Phase, Sources: []public.MaintenanceSource{source}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: p.Payload}, nil
	}
	return config
}

func (s *SQLiteStore) providerSource(ctx context.Context, c *sql.Conn, p sqliteguard.Plan) (public.MaintenanceSource, error) {
	var out public.MaintenanceSource
	// Verify namespace/root on this caller's transaction, never through a service
	// that borrows the store's only connection again.
	if err := s.migrationConfig().Verify(ctx, c, p); err != nil {
		return out, err
	}
	identity, err := sqliteguard.FileIdentity(s.dbPath)
	if err != nil {
		return out, err
	}
	tables, err := providerM0Tables(ctx, c)
	if err != nil {
		return out, err
	}
	capture, err := sqliteguard.CaptureSourceOn(ctx, c, tables)
	if err != nil {
		return out, err
	}
	query := localMaintenanceQuery{Version: 1, Query: "source-rows", SourceIdentity: identity, Selection: "legacy-intents"}
	payload, err := localQueryPayload(query)
	if err != nil {
		return out, err
	}
	query.Query, query.Selection = "backup-image", "complete-store"
	snapshot, err := localQueryPayload(query)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(capture.Tables)
	if err != nil {
		return out, err
	}
	out = public.MaintenanceSource{SourceID: "provider:" + identity, OwnerID: "provider", StoreID: p.ProviderNamespace, Root: s.projectRoot, Aliases: []string{}, Identity: identity, SchemaDigest: capture.SchemaDigest, LogicalDigest: capture.Fingerprint, ExportDigest: public.MaintenanceBytesDigest(raw), PreconditionsClear: true, PreconditionDigest: public.MaintenanceBytesDigest([]byte("provider-readable")), InventoryRequest: payload, SnapshotRequest: snapshot, Payload: payload}
	return out, nil
}
func localQueryPayload(query localMaintenanceQuery) (public.MaintenancePayload, error) {
	raw, err := json.Marshal(query)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	return public.MaintenancePayload{Format: "local-maintenance-query-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}, nil
}

// M0ProviderSelection is an explicit inactive composition, not ordinary storage
// routing. No native database, witness directory or SQL descriptor is accepted.
type M0ProviderSelection struct{ DBPath, ProjectRoot, Namespace string }
type M0ProviderOwner struct {
	*sqliteguard.Owner
	store    *SQLiteStore
	plan     localMaintenancePlan
	selected M0ProviderSelection
}
type m0ProviderPath struct {
	absolute, identity string
	source, parent     os.FileInfo
}
type m0CoverageSite struct{ Class, Path, Symbol, Platform, DefinitionDigest, ProofRevision string }

var m0ProviderCoverageSites = []m0CoverageSite{{Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "M0ProviderOwner", Platform: "maintenance_sources.go:", DefinitionDigest: "8996d40e66849c51a627fe3d88281d9ca9f6b4d759c2bb67fd11fa426dfaa262", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "M0ProviderSelection", Platform: "maintenance_sources.go:", DefinitionDigest: "76f345114bbd371ff7d54a5f1e041adc21cd7ce8d77373d23f82405c9368e820", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "OpenM0Provider", Platform: "maintenance_sources.go:", DefinitionDigest: "63dd417e59911565aa99f76eaf26e3b43ec4cd883752e67467bfaf8b4f5955a8", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "PreflightM0Provider", Platform: "maintenance_sources.go:", DefinitionDigest: "018c342d931c7a658a8a73da6e7388e787701eee0234b85692668e8ed80c7f84", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "localQueryPayload", Platform: "maintenance_sources.go:", DefinitionDigest: "5edf69ba7ad7126de411ba1c154889e84f7971e3f4df89e5e6dd0185b2c19370", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "m0CoverageSite", Platform: "maintenance_sources.go:", DefinitionDigest: "50dec0d104145333496ef0bc0d27f4e4a8c8647f2071be0a1fded98a4e82f89e", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "m0ProviderCoverage", Platform: "maintenance_sources.go:", DefinitionDigest: "1500116a8caa79a518ec4f2033a6c441381420e976913f5bc2bd1d48a5cc8c65", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "m0ProviderCoverageSites", Platform: "maintenance_sources.go:", DefinitionDigest: "1c10828e378e8692822382224e287634b70a44c4f4d09b8216056b3261972a94", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "m0ProviderPath", Platform: "maintenance_sources.go:", DefinitionDigest: "d63e07b62303d69d496b6b085ee49fc5f720319a358dbbf5370d9e1751761897", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "m0ProviderPrecondition", Platform: "maintenance_sources.go:", DefinitionDigest: "978b74cb8995194cfbdf3c1bcaa1c6132cb55b754cd2dfb708fc80584c4d824b", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "openM0ProviderExisting", Platform: "maintenance_sources.go:", DefinitionDigest: "7f5fb8a0157357f52562d9853a7f6048905e650716c762720ff1995fddce5d4a", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Clear", Platform: "maintenance_sources.go:", DefinitionDigest: "28df618a66e0beeb4e51d7ced4489745f6d7348576426ac0cf4f5f28fa6e4d64", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Empty", Platform: "maintenance_sources.go:", DefinitionDigest: "514e178bbeb6577d6cd49c9265a4d99b5fdda6273884cd8aa90fb65fbbe47027", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Export", Platform: "maintenance_sources.go:", DefinitionDigest: "b9fe38481553dc79721fbb3093b616e310daf05fca5a6de436acf55c0af6d54a", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Hash", Platform: "maintenance_sources.go:", DefinitionDigest: "7d35c1394c1fffa25b028a8be7e0984adc8e3980f3c0950ab7df952cb2c7ba2e", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Head", Platform: "maintenance_sources.go:", DefinitionDigest: "5f7852195222b8e2ddbf8e9e3f82a077fd6ec485d42ccceccdf73fa32a3d4de3", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Image", Platform: "maintenance_sources.go:", DefinitionDigest: "8765d26f835c258b98475987df68fbf03e4bd24dcb25946370eb06b1808a887b", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0LoadOperation", Platform: "maintenance_sources.go:", DefinitionDigest: "1b341b8e27dc36be38c4b63bfee28ab028d5e9cd9492bbf8e995763d3a7c6657", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0NeutralPages", Platform: "maintenance_sources.go:", DefinitionDigest: "c42c685a3b390f4f562f8e84a4e30d20acb230c28273bc1f86482ce177e3fc35", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0NeutralRows", Platform: "maintenance_sources.go:", DefinitionDigest: "7adae9e613755cd619dac92b75583ad3c6173cde38429b461b842368138eb1c5", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Operation", Platform: "maintenance_sources.go:", DefinitionDigest: "35fcb9ea3deb6157a109f1b4115f6ffe372c8bade991a0f04d4bb71f556d7e54", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Operations", Platform: "maintenance_sources.go:", DefinitionDigest: "fafb877400752fe00f57eefb16e623830d141496044b9dfe9ee21378dee882b5", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Plan", Platform: "maintenance_sources.go:", DefinitionDigest: "b5bc3c79e64429ba60423a00eb58f3a5b5735f67d32efd7cfd12a7077f19f5c6", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Records", Platform: "maintenance_sources.go:", DefinitionDigest: "ca939ab8bfbdba471d9d5f03aba8065a9a0b2e7e8530a945eeb3cc333f5b767a", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Result", Platform: "maintenance_sources.go:", DefinitionDigest: "bb940e2dff5a56f5b15d6db50caf60a6b52292d60b0e1b6d8dd9aca9f0f8fdc8", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Source", Platform: "maintenance_sources.go:", DefinitionDigest: "cca49e9bcb1285ad78373e36df768056cdcc0ffd9b7f31ef9ed37ea9570402c3", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Tables", Platform: "maintenance_sources.go:", DefinitionDigest: "9de68fb72f4ab842f4f89fbb77474b101717825e72525f03e4b2e2d73bb86aab", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0Unsupported", Platform: "maintenance_sources.go:", DefinitionDigest: "cc5a4c062ca47163e445b17438d50e094a07aa91d1077b5c971a2c61e99a1916", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "providerM0View", Platform: "maintenance_sources.go:", DefinitionDigest: "6490173f39106047a33641fedba8f9b8f55586931179dcbda3d0ce149c71aaa2", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "selectM0ProviderPath", Platform: "maintenance_sources.go:", DefinitionDigest: "408e6fee635802c85aa08371052318fb6ca14c502c73a1c710870a353111b5aa", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "validateM0ProviderSelection", Platform: "maintenance_sources.go:", DefinitionDigest: "5c27ea664fb40b8ad7bdd3c9a5e12a2920866799f5fa6ceb45de3576bbf1ceec", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.Close", Platform: "maintenance_sources.go:", DefinitionDigest: "89acbcc342d976aa1b58dcb34697520b2a6a0113493da549ae0d414fe6dc127c", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.Prepare", Platform: "maintenance_sources.go:", DefinitionDigest: "2345364a10e2b006e6bde6d0e1b42580d006ca46ed71382c1e6421d2c99bfcb0", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.ReadM0Views", Platform: "maintenance_sources.go:", DefinitionDigest: "f28eabe96df3b756c793b18521125287672c4915efb701c052685b881caf35ef", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"M0ProviderOwner\"}}.Target", Platform: "maintenance_sources.go:", DefinitionDigest: "f133aa793c168330b299c0256ec8ade9f435d1239bc24305bd8f38470b263563", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.completeM0Config", Platform: "maintenance_sources.go:", DefinitionDigest: "a3832a27435d0195331f7d4e6d790de19989f02eca30664bbaba4691fdf85d45", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.currentM0ProviderSources", Platform: "maintenance_sources.go:", DefinitionDigest: "47f1c7db6044cf7c15e3de0753369377efe7690637e258e7131bebfe87f861bf", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.loadM0ProviderImage", Platform: "maintenance_sources.go:", DefinitionDigest: "6a919e8553353b93a05758b613a33947f9f6fe214b8e558c5c2edfa5f0e9e947", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.m0Config", Platform: "maintenance_sources.go:", DefinitionDigest: "e5257c87185ebd35f6d5cac8ea039b488b3b1fadb83be07cd2ec4954675cab91", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.operateM0Provider", Platform: "maintenance_sources.go:", DefinitionDigest: "a17177c271eaa91160a6dd0631a8d034e9e2c4df1ab4b964bbc08288936efd0a", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.providerSource", Platform: "maintenance_sources.go:", DefinitionDigest: "2ac2ce04999055dd09098485d62bb70b3e99f3ec3bcdfc3327543587bac47303", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "applyM0ProviderEvidence", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "7ab847b6adab4ab01c3194085f929c2f9f6269c444d3dbf739bc8d1bc2f30aeb", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "decodeM0WitnessTransport", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "cf62638a9c0796c2370924975e5ee5d0de7c04828e823c7b24098f6a0662ef9c", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "prepareM0ProviderCommand", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "548b3f60250ba35aea9a612ef6fc05aa5c26e0f3805af4c4db1b2ed6df767ff7", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "providerM0CompleteVersion", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "d7d9734e3689cadafc75aa0947abb524d38135b9703b12b966d849e7bb06e7b9", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "providerM0Read", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "6e3778fbb12b19ac8c1074177b7f8c44a8f1a77e910ad7a759af1d3244e5e178", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "validateM0ProviderInputs", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "161e9ab077b3ce8832f148a5f5caeaed0b8d3a9cb8ecd6ffddf70c43e6ee742e", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "validateM0WitnessBindings", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "fbdad268bc1b1295d098dedaa08efa2d65a614cb7cad236bec8e3e11ba46ecfb", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", Symbol: "{\"@\":\"ast.StarExpr\",\"X\":{\"@\":\"ast.Ident\",\"Name\":\"SQLiteStore\"}}.stageM0Provider", Platform: "maintenance_sources_complete.go:", DefinitionDigest: "dfb53e2c67f6ac8db3eb8727b5bf972d4ac0ae508654a6b500f007f013c48ea2", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_vector.go", Symbol: "checkM0ProviderProofImage", Platform: "maintenance_sources_vector.go:", DefinitionDigest: "5ce1582205b9a87bfc6fd50a4eaee523efeb9461d4bef7717bdc7b79f79538b5", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_vector.go", Symbol: "checkM0ProviderRevision", Platform: "maintenance_sources_vector.go:", DefinitionDigest: "25f14c42b7481fc7bf482fea70cbf8cbd4e8dc6e12d0c6598d5d284bd1ef7a96", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_vector.go", Symbol: "providerM0OwnSource", Platform: "maintenance_sources_vector.go:", DefinitionDigest: "54210e425bb7f73445b66c06fe7b9206a6304cbdf5588d564acc3a4de8747663", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_vector.go", Symbol: "providerM0ProofRows", Platform: "maintenance_sources_vector.go:", DefinitionDigest: "272a2a46efe6950025cd6ee8cf9c34909642b14faf3fbedea77200bd3dc9dfdd", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_vector.go", Symbol: "providerM0Rows", Platform: "maintenance_sources_vector.go:", DefinitionDigest: "4ad7cf4dbb7844f9c482220f9513739ddc26f1383bc0a75fdf1b996c589259c1", ProofRevision: "provider-m0-existing-session-v1"}, {Class: "E29", Path: "plugins/weft-local/internal/storage/sqlite/maintenance_sources_vector.go", Symbol: "providerM0WitnessBasis", Platform: "maintenance_sources_vector.go:", DefinitionDigest: "f9be4267b0f420303842d470b5a5ec485dcfd059b719b440e96e70e5e9cb12f0", ProofRevision: "provider-m0-existing-session-v1"}}

func providerM0Hash(value any) string {
	raw, _ := json.Marshal(value)
	return public.MaintenanceBytesDigest(raw)
}
func providerM0Unsupported(method string, p public.MaintenanceRequest) error {
	return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
}
func m0ProviderCoverage() (sqliteguard.CoverageDeclaration, string, error) {
	d := sqliteguard.CoverageDeclaration{OwnerID: "provider", Required: []string{}, Guarded: []string{}}
	sites := map[string]bool{}
	classes := map[string]bool{}
	for _, site := range m0ProviderCoverageSites {
		key := site.Path + ":" + site.Symbol + ":" + site.Platform
		if sites[key] || site.Class != "E29" || site.Path == "" || site.Symbol == "" || !public.ValidLifecycleDigest(site.DefinitionDigest) || site.ProofRevision != "provider-m0-existing-session-v1" {
			return d, "", sqliteguard.ErrConflict
		}
		sites[key] = true
		classes[site.Class] = true
	}
	if len(classes) == 0 {
		return d, "", sqliteguard.ErrConflict
	}
	for class := range classes {
		d.Required = append(d.Required, class)
		d.Guarded = append(d.Guarded, class)
	}
	slices.Sort(d.Required)
	slices.Sort(d.Guarded)
	revision := providerM0Hash(m0ProviderCoverageSites)
	d.Revision = "m0-provider-v1:" + revision
	return d, revision, nil
}
func m0ProviderPrecondition(identity, namespace, root, observation string) (string, error) {
	_, revision, err := m0ProviderCoverage()
	if err != nil {
		return "", err
	}
	return providerM0Hash([]string{revision, identity, namespace, root, observation}), nil
}
func PreflightM0Provider(intent public.MaintenancePayload, method string, p public.MaintenanceRequest) error {
	plan, err := decodeLocalMaintenancePlan(intent, false)
	if err != nil || !providerM0CompleteVersion(plan.Version) {
		return providerM0Unsupported(method, p)
	}
	selected := plan.Mappings[0]
	if p.Session.Target != (public.MaintenanceTarget{OwnerID: "provider", StoreID: selected.DestinationNamespace, Root: selected.DestinationRoot}) || p.Session.Plan.PlanID != plan.MigrationID {
		return sqliteguard.ErrConflict
	}
	switch method {
	case public.MethodMaintenanceSessionState:
		if !p.Prepare {
			break
		}
		fallthrough
	case public.MethodMaintenanceSessionBegin, public.MethodMaintenanceSessionResume:
		prepared := method != public.MethodMaintenanceSessionState
		actual, e := decodeLocalMaintenancePlan(p.Payload, prepared)
		if e != nil || !providerM0CompleteVersion(actual.Version) || actual.MigrationID != plan.MigrationID || !reflect.DeepEqual(actual.Mappings, plan.Mappings) {
			return providerM0Unsupported(method, p)
		}
	case public.MethodMaintenanceSourceInventory, public.MethodMaintenanceSnapshot:
		if _, err = decodeLocalMaintenanceQuery(p.Payload, method); err != nil {
			return err
		}
	case public.MethodMaintenanceProgress:
		if p.Mode == "apply" {
			if len(p.Commands) != 1 {
				return sqliteguard.ErrConflict
			}
			return plan.ValidateM0Payload(p.Commands[0].Payload)
		}
		if p.Mode != "prepare" {
			return sqliteguard.ErrConflict
		}
	default:
		return providerM0Unsupported(method, p)
	}
	if len(p.Sources) > 0 || len(p.Targets) > 0 {
		if _, e := maintenance.BuildM0OwnerRegistry(p.Sources, p.Targets); e != nil {
			return errors.Join(sqliteguard.ErrConflict, e)
		}
	}
	_, err = public.EncodeMaintenanceParams(method, p)
	return err
}
func validateM0ProviderSelection(selected M0ProviderSelection, plan localMaintenancePlan) error {
	if !localMaintenanceRoot(selected.DBPath) || !localMaintenanceRoot(selected.ProjectRoot) || !localMaintenanceID(selected.Namespace) || !providerM0CompleteVersion(plan.Version) {
		return sqliteguard.ErrConflict
	}
	for _, m := range plan.Mappings {
		if m.DestinationNamespace != selected.Namespace || m.DestinationRoot != selected.ProjectRoot {
			return sqliteguard.ErrConflict
		}
	}
	return nil
}
func selectM0ProviderPath(selected M0ProviderSelection) (out m0ProviderPath, err error) {
	out.absolute = selected.DBPath
	if !localMaintenanceRoot(out.absolute) {
		return out, sqliteguard.ErrConflict
	}
	resolved, err := filepath.EvalSymlinks(out.absolute)
	if err != nil {
		return out, err
	}
	if resolved != out.absolute {
		return out, sqliteguard.ErrConflict
	}
	out.source, err = os.Stat(out.absolute)
	if err != nil {
		return out, err
	}
	out.parent, err = os.Stat(filepath.Dir(out.absolute))
	if err != nil {
		return out, err
	}
	if !out.source.Mode().IsRegular() || !out.parent.IsDir() {
		return out, sqliteguard.ErrConflict
	}
	for _, info := range []os.FileInfo{out.source, out.parent} {
		native := reflect.Indirect(reflect.ValueOf(info.Sys()))
		if !native.IsValid() || native.Kind() != reflect.Struct {
			return out, sqliteguard.ErrConflict
		}
		uid := native.FieldByName("Uid")
		if !uid.CanUint() || strconv.FormatUint(uid.Uint(), 10) != strconv.Itoa(os.Geteuid()) {
			return out, sqliteguard.ErrConflict
		}
	}
	out.identity, err = sqliteguard.FileIdentity(out.absolute)
	return out, err
}
func openM0ProviderExisting(ctx context.Context, selected M0ProviderSelection, path m0ProviderPath) (out *SQLiteStore, err error) {
	guard, err := lockSQLiteProject(path.absolute, false)
	if err != nil {
		return nil, err
	}
	defer func() { finishSQLiteProjectOpen(guard, out) }()
	// This split is the production select/open lifecycle, allowing a real stale
	// selection to refuse without a creation fallback or checkpoint hook.
	db, boundary, err := sqliteguard.Open(sqliteuri.File(path.absolute, "mode=rw"), "decision_migration_control", []string{"PRAGMA busy_timeout=5000"})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	db.SetMaxOpenConns(1)
	if err = db.PingContext(ctx); err != nil {
		return nil, errors.Join(sqliteguard.ErrConflict, err)
	}
	out = &SQLiteStore{db: db, dbPath: path.absolute, projectRoot: selected.ProjectRoot, maintenance: true, exportEnabled: false}
	if err = out.verifyDecisionMaintenanceOpen(); err != nil {
		return nil, err
	}
	source, e := os.Stat(path.absolute)
	if e != nil {
		return nil, e
	}
	parent, e := os.Stat(filepath.Dir(path.absolute))
	if e != nil {
		return nil, e
	}
	identity, e := sqliteguard.FileIdentity(path.absolute)
	if e != nil {
		return nil, e
	}
	if !os.SameFile(path.source, source) || !os.SameFile(path.parent, parent) || identity != path.identity {
		return nil, sqliteguard.ErrConflict
	}
	namespace, e := queueDedupNamespace(ctx, db)
	if e != nil {
		return nil, e
	}
	if namespace != selected.Namespace {
		return nil, sqliteguard.ErrConflict
	}
	boundary.Enable()
	return out, nil
}
func OpenM0Provider(ctx context.Context, selected M0ProviderSelection, payload public.MaintenancePayload) (*M0ProviderOwner, error) {
	plan, err := decodeLocalMaintenancePlan(payload, false)
	if err != nil || !providerM0CompleteVersion(plan.Version) {
		return nil, providerM0Unsupported(public.MethodMaintenanceSessionState, public.MaintenanceRequest{})
	}
	if err = validateM0ProviderSelection(selected, plan); err != nil {
		return nil, err
	}
	if _, _, err = m0ProviderCoverage(); err != nil {
		return nil, err
	}
	path, err := selectM0ProviderPath(selected)
	if err != nil {
		return nil, err
	}
	found := false
	for _, m := range plan.Mappings {
		if m.SourceIdentity == path.identity {
			if m.SourceRoot != selected.ProjectRoot {
				return nil, sqliteguard.ErrConflict
			}
			found = true
		}
	}
	if !found {
		return nil, sqliteguard.ErrConflict
	}
	store, err := openM0ProviderExisting(ctx, selected, path)
	if err != nil {
		return nil, err
	}
	h := &M0ProviderOwner{store: store, plan: plan, selected: selected}
	h.Owner = sqliteguard.NewOwner(store.db, store.completeM0Config(plan, func() *sqliteguard.Owner { return h.Owner }))
	return h, nil
}
func (h *M0ProviderOwner) Close() error { return h.store.Close() }
func (h *M0ProviderOwner) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	namespace, err := queueDedupNamespace(sqliteguard.OwnerReadContext(ctx), h.store.db)
	if err != nil || namespace != h.selected.Namespace {
		return public.MaintenanceTarget{}, errors.Join(err, sqliteguard.ErrConflict)
	}
	return public.MaintenanceTarget{OwnerID: "provider", StoreID: namespace, Root: h.selected.ProjectRoot}, nil
}
func providerM0Plan(plan localMaintenancePlan, selected M0ProviderSelection) (sqliteguard.Plan, error) {
	mappings := []sqliteguard.Mapping{}
	for _, m := range plan.Mappings {
		mappings = append(mappings, sqliteguard.Mapping{SourceIdentity: m.SourceIdentity, SourceRoot: m.SourceRoot, ProviderNamespace: m.DestinationNamespace, RepoRoot: m.DestinationRoot})
	}
	digest, err := sqliteguard.MappingDigest(mappings)
	fingerprint := plan.SourceFingerprint
	if fingerprint == "" {
		fingerprint = public.MaintenanceBytesDigest(nil)
	}
	return sqliteguard.Plan{ID: plan.MigrationID, SourceFingerprint: fingerprint, MappingDigest: digest, ProviderNamespace: selected.Namespace, RepoRoot: selected.ProjectRoot, Mappings: mappings}, err
}
func providerM0Empty(p public.MaintenanceRequest, state sqliteguard.State) public.MaintenanceResult {
	var payload public.MaintenancePayload
	if p.Mode == "prepare" {
		// The generic result codec accepts this format and requires a non-nil
		// byte vector plus its digest (maintenance_session_codec.go:171-173).
		payload = public.MaintenancePayload{Format: "maintenance-progress-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}
	} else {
		payload = p.Payload
	}
	return public.MaintenanceResult{Version: 1, Session: p.Session, Phase: state.Phase, Sources: []public.MaintenanceSource{}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: payload}
}
func providerM0Clear(ctx context.Context, c *sql.Conn) error {
	var busy int
	err := c.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM task_queue WHERE status='leased')+(SELECT count(*) FROM task_completion_locks)+(SELECT count(*) FROM worker_process_holds WHERE capacity_state='held' OR material_state='unknown')`).Scan(&busy)
	if err != nil {
		return err
	}
	if busy != 0 {
		return sqliteguard.ErrConflict
	}
	return nil
}
func (s *SQLiteStore) completeM0Config(plan localMaintenancePlan, owner func() *sqliteguard.Owner) sqliteguard.Config {
	config := s.migrationConfig()
	config.SourcePath = s.dbPath
	declaration, _, _ := m0ProviderCoverage()
	config.Coverage = &declaration
	raw, _ := json.Marshal(plan)
	intent := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	config.Preflight = func(method string, p public.MaintenanceRequest) error { return PreflightM0Provider(intent, method, p) }
	config.Quiescence = func(method string, p public.MaintenanceRequest) (err error) {
		if !s.DecisionMaintenanceHandle() {
			return providerM0Unsupported(method, p)
		}
		return providerM0Read(sqliteguard.OwnerReadContext(context.Background()), s.dbPath, func(c *sql.Conn) error { return providerM0Clear(context.Background(), c) })
	}

	config.CurrentSources = s.currentM0ProviderSources
	config.Stage = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest) error {
		return s.stageM0Provider(ctx, c, state, p, owner())
	}
	config.Operate = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		return s.operateM0Provider(ctx, c, state, method, p, heads, owner())
	}
	return config
}
func (s *SQLiteStore) currentM0ProviderSources(ctx context.Context, c *sql.Conn, plan sqliteguard.Plan) ([]public.MaintenanceSource, error) {
	if err := checkM0ProviderRevision(plan); err != nil {
		return nil, err
	}
	if !s.DecisionMaintenanceHandle() {
		return nil, sqliteguard.ErrConflict
	}
	if err := providerM0Clear(ctx, c); err != nil {
		return nil, err
	}
	source, err := s.providerSource(ctx, c, plan)
	if err != nil {
		return nil, err
	}
	records, err := providerM0Records(ctx, c, source.Identity)
	if err != nil {
		return nil, err
	}
	evidence := []json.RawMessage{}
	rows, err := c.QueryContext(ctx, "SELECT original FROM decision_migration_receipts WHERE substr(step_id,1,24)='maintenance:m0-evidence:' ORDER BY step_id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			break
		}
		evidence = append(evidence, bytes.Clone(raw))
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	source.LogicalDigest = providerM0Hash([]any{source.LogicalDigest, evidence})
	source.ExportDigest = providerM0Hash(records)
	source.PreconditionDigest, err = m0ProviderPrecondition(source.Identity, plan.ProviderNamespace, plan.RepoRoot, source.LogicalDigest)
	return []public.MaintenanceSource{source}, err
}
func (h *M0ProviderOwner) Prepare(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	original, err := json.Marshal(h.plan)
	if err != nil {
		return out, err
	}
	intent := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: original, Digest: public.MaintenanceBytesDigest(original)}
	if err = PreflightM0Provider(intent, public.MethodMaintenanceSessionState, p); err != nil {
		return out, err
	}
	local, err := decodeLocalMaintenancePlan(p.Payload, false)
	if err != nil {
		return out, err
	}
	if err = validateM0ProviderSelection(h.selected, local); err != nil {
		return out, err
	}
	plan, err := providerM0Plan(local, h.selected)
	if err != nil {
		return out, err
	}
	err = h.WithPreparedObservation(ctx, plan, p, func(scoped context.Context) (err error) {
		return providerM0Read(sqliteguard.OwnerReadContext(scoped), h.store.dbPath, func(c *sql.Conn) error {
			sources, err := h.store.currentM0ProviderSources(sqliteguard.OwnerReadContext(scoped), c, plan)
			if err != nil {
				return err
			}
			local.SourceFingerprint = providerM0Hash(sources)
			local.MappingDigest = plan.MappingDigest
			raw, err := json.Marshal(local)
			if err != nil {
				return err
			}
			out = providerM0Empty(p, sqliteguard.State{Phase: "available"})
			out.Prepared = true
			out.Sources = sources
			out.Payload = public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
			return nil
		})
	})
	return out, err
}
func providerM0Records(ctx context.Context, c *sql.Conn, identity string) (out []localMaintenanceRecord, err error) {
	rows, err := c.QueryContext(ctx, "SELECT pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at FROM pending_escalations ORDER BY pause_id")
	if err != nil {
		return nil, err
	}
	out = []localMaintenanceRecord{}
	for rows.Next() {
		var row localMaintenanceIntentRow
		var consumed sql.NullString
		if err = rows.Scan(&row.PauseID, &row.TaskID, &row.ProjectRoot, &row.PayloadVersion, &row.EventJSON, &row.CreatedAt, &consumed); err != nil {
			break
		}
		if consumed.Valid {
			row.ConsumedAt = &consumed.String
		}
		raw, e := json.Marshal(row)
		if e != nil {
			err = e
			break
		}
		out = append(out, localMaintenanceRecord{Version: 1, Kind: "intent", SourceIdentity: identity, SourceID: row.PauseID, Ordinal: uint64(len(out)), OriginalFormat: "local-intent-v1", OriginalBytes: raw, OriginalDigest: public.MaintenanceBytesDigest(raw)})
	}
	return out, errors.Join(err, rows.Err(), rows.Close())
}
func providerM0Result(format string, value any) (public.MaintenancePayload, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	result := localMaintenanceResult{Version: 1, ResultFormat: format, OriginalResult: raw, ResultDigest: public.MaintenanceBytesDigest(raw)}
	encoded, err := json.Marshal(result)
	return public.MaintenancePayload{Format: "local-maintenance-result-v1", Data: encoded, Digest: public.MaintenanceBytesDigest(encoded)}, err
}

// providerM0Rows serializes every row, including consumed intents. It never
// calls the pending-only operational outbox reader.
type providerM0Operation struct {
	Version     int             `json:"version"`
	Method      string          `json:"method"`
	Fingerprint string          `json:"fingerprint"`
	Request     json.RawMessage `json:"request"`
	Result      json.RawMessage `json:"result"`
}

func providerM0Source(state sqliteguard.State, id string) (public.MaintenanceSource, error) {
	if state.Plan.Maintenance != nil {
		for _, source := range state.Plan.Maintenance.Sources {
			if source.SourceID == id {
				return source, nil
			}
		}
	}
	return public.MaintenanceSource{}, sqliteguard.ErrConflict
}
func providerM0Head(heads []public.MaintenanceCheckpoint, id string) (public.MaintenanceCheckpoint, error) {
	for _, head := range heads {
		if head.SourceID == id {
			return head, nil
		}
	}
	return public.MaintenanceCheckpoint{}, sqliteguard.ErrConflict
}
func providerM0Image(image public.MaintenanceExport) string {
	return providerM0Hash([]any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest})
}
func providerM0View(source, tag, image string) string {
	return "m0v:" + providerM0Hash([]any{1, source, tag, image})
}
func providerM0Export(p public.MaintenanceRequest, source public.MaintenanceSource, head public.MaintenanceCheckpoint, kind string, payload public.MaintenancePayload) public.MaintenanceExport {
	return public.MaintenanceExport{Issuer: p.Session.Target, PlanID: p.Session.Plan.PlanID, ManifestDigest: p.Session.Plan.ManifestDigest, SourceID: source.SourceID, SourceIdentity: source.Identity, SnapshotID: p.SnapshotID, Kind: kind, Checkpoint: head, Payload: payload, Complete: true}
}
func providerM0Operations(ctx context.Context, c *sql.Conn, state sqliteguard.State) (out []string, err error) {
	rows, err := c.QueryContext(ctx, "SELECT step_id FROM decision_migration_receipts WHERE migration_id=? AND substr(step_id,1,22)='maintenance:operation:' ORDER BY step_id", state.Plan.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		out = append(out, id)
	}
	return out, errors.Join(err, rows.Err(), rows.Close())
}
func providerM0LoadOperation(ctx context.Context, c *sql.Conn, state sqliteguard.State, step string) (op providerM0Operation, result public.MaintenanceResult, err error) {
	var raw []byte
	var kind, target, digest string
	var epoch int64
	err = c.QueryRowContext(ctx, "SELECT epoch,kind,target_id,command_digest,original FROM decision_migration_receipts WHERE migration_id=? AND step_id=?", state.Plan.ID, step).Scan(&epoch, &kind, &target, &digest, &raw)
	if err != nil {
		return op, result, err
	}
	if err = jsonstrict.Decode(raw, &op); err != nil {
		return op, result, err
	}
	request, err := public.DecodeMaintenanceParams(op.Method, op.Request)
	if err != nil {
		return op, result, err
	}
	result, err = public.DecodeMaintenanceResponse(op.Method, request, op.Result)
	if err != nil {
		return op, result, err
	}
	expected, err := public.MaintenanceRequestDigest(op.Method, request)
	if err != nil {
		return op, result, err
	}
	if state.Plan.Maintenance == nil {
		return op, result, sqliteguard.ErrConflict
	}
	scope := state.Plan.Maintenance.Session
	if op.Version != 1 || op.Fingerprint != state.Plan.SourceFingerprint || kind != "inventory" || target != state.Plan.ID || epoch < 1 || epoch > state.Epoch || digest != expected || len(result.Receipts) != 1 || result.Receipts[0].CommandDigest != digest || result.Receipts[0].OperationID != request.OperationID || result.Session.Epoch != strconv.FormatInt(epoch, 10) || request.Session.Target != scope.Target || request.Session.Plan != scope.Plan || request.Session.SessionID != scope.SessionID || request.Session.PrincipalID != scope.PrincipalID {
		return op, result, sqliteguard.ErrConflict
	}
	return op, result, nil
}
func providerM0NeutralPages(rows maintenance.SourceRows) ([]public.MaintenancePayload, error) {
	pages := []public.MaintenancePayload{}
	for first := 0; first < len(rows.Records) || first == 0; first += 64 {
		end := min(first+64, len(rows.Records))
		page := rows
		page.RecordIDs = rows.RecordIDs[first:end]
		page.RecordFormats = rows.RecordFormats[first:end]
		page.Ordinals = rows.Ordinals[first:end]
		page.Records = rows.Records[first:end]
		payload, err := maintenance.EncodeSourceRows(page)
		if err != nil {
			return nil, err
		}
		pages = append(pages, payload)
		if end == len(rows.Records) {
			break
		}
	}
	return pages, nil
}
func providerM0NeutralRows(pages []public.MaintenancePayload) (maintenance.SourceRows, error) {
	out := maintenance.SourceRows{Version: 1, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	seen := map[string]bool{}
	for _, payload := range pages {
		rows, err := maintenance.DecodeSourceRows(payload)
		if err != nil {
			return out, err
		}
		if out.SourceID != "" && (out.SourceID != rows.SourceID || out.SchemaDigest != rows.SchemaDigest) {
			return out, sqliteguard.ErrConflict
		}
		out.SourceID = rows.SourceID
		out.SchemaDigest = rows.SchemaDigest
		for i, id := range rows.RecordIDs {
			if seen[id] || rows.Ordinals[i] != uint64(len(out.Records)) {
				return out, sqliteguard.ErrConflict
			}
			seen[id] = true
			out.RecordIDs = append(out.RecordIDs, id)
			out.RecordFormats = append(out.RecordFormats, rows.RecordFormats[i])
			out.Ordinals = append(out.Ordinals, rows.Ordinals[i])
			out.Records = append(out.Records, rows.Records[i])
		}
	}
	return out, nil
}
func providerM0Tables(ctx context.Context, c *sql.Conn) (tables []string, err error) {
	rows, err := c.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name NOT IN ('decision_migration_control','decision_migration_receipts') ORDER BY name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			break
		}
		tables = append(tables, name)
	}
	return tables, errors.Join(err, rows.Err(), rows.Close())
}
func (s *SQLiteStore) loadM0ProviderImage(ctx context.Context, c *sql.Conn, state sqliteguard.State, view string) (artifact sqliteguard.SnapshotArtifact, result public.MaintenanceResult, err error) {
	steps, err := providerM0Operations(ctx, c, state)
	if err != nil {
		return artifact, result, err
	}
	for _, step := range steps {
		op, r, e := providerM0LoadOperation(ctx, c, state, step)
		if e != nil {
			return artifact, result, e
		}
		if op.Method != public.MethodMaintenanceSnapshot {
			continue
		}
		if len(r.Exports) != 1 || len(r.Artifacts) != 1 {
			return artifact, result, sqliteguard.ErrConflict
		}
		image := r.Exports[0]
		imageID := providerM0Image(image)
		if view != providerM0View(image.SourceID, "image", imageID) && view != providerM0View(image.SourceID, "data", imageID) && view != providerM0View(image.SourceID, "session-proof", imageID) {
			continue
		}
		request, e := public.DecodeMaintenanceParams(op.Method, op.Request)
		if e != nil {
			return artifact, result, e
		}
		var raw []byte
		var kind, target, key string
		var epoch int64
		e = c.QueryRowContext(ctx, "SELECT epoch,kind,target_id,command_digest,original FROM decision_migration_receipts WHERE migration_id=? AND step_id=?", state.Plan.ID, "maintenance:artifact:"+public.MaintenanceBytesDigest([]byte(request.OperationID))).Scan(&epoch, &kind, &target, &key, &raw)
		if e != nil {
			return artifact, result, e
		}
		if e = jsonstrict.Decode(raw, &artifact); e != nil {
			return artifact, result, e
		}
		if epoch <= 0 || epoch > state.Epoch || kind != "inventory" || target != state.Plan.ID || !public.ValidLifecycleDigest(key) || artifact.Path != filepath.Join(filepath.Dir(s.dbPath), "maintenance", key, "snapshot") || image.ArtifactDigest != artifact.Digest || r.Artifacts[0].ContentDigest != artifact.Digest || r.Artifacts[0].LogicalDigest != artifact.Fingerprint || r.Artifacts[0].ArtifactID != image.ArtifactID {
			return artifact, result, sqliteguard.ErrConflict
		}
		return artifact, r, nil
	}
	return artifact, result, sqliteguard.ErrConflict
}
func (h *M0ProviderOwner) ReadM0Views(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	if p.OperationID != "" {
		return h.ReadSession(ctx, p)
	}
	if err = h.PreflightMaintenance(public.MethodMaintenanceSessionState, p); err != nil {
		return out, err
	}
	err = providerM0Read(sqliteguard.OwnerReadContext(ctx), h.store.dbPath, func(c *sql.Conn) error {
		state, err := h.StateOn(sqliteguard.OwnerReadContext(ctx), c)
		if err != nil {
			return err
		}
		out = providerM0Empty(p, state)
		operations, err := providerM0Operations(sqliteguard.OwnerReadContext(ctx), c, state)
		if err != nil {
			return err
		}
		type descriptor struct {
			Source public.MaintenanceSource
			View   string
		}
		views := []descriptor{}
		for _, step := range operations {
			op, r, e := providerM0LoadOperation(sqliteguard.OwnerReadContext(ctx), c, state, step)
			if e != nil {
				return e
			}
			if op.Method != public.MethodMaintenanceSnapshot {
				continue
			}
			source, e := providerM0OwnSource(state)
			if e != nil {
				return e
			}
			if r.Exports[0].SourceID != source.SourceID {
				return sqliteguard.ErrConflict
			}
			for _, tag := range []string{"data", "session-proof"} {
				if tag == "session-proof" && r.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
					continue
				}
				described := source
				if tag == "session-proof" {
					described.InventoryRequest, e = localQueryPayload(localMaintenanceQuery{Version: 1, Query: "source-rows", SourceIdentity: source.Identity, Selection: "session-proof"})
					if e != nil {
						return e
					}
				}
				views = append(views, descriptor{described, providerM0View(source.SourceID, tag, providerM0Image(r.Exports[0]))})
			}
		}
		revision := providerM0Hash(views)
		index := uint64(0)
		if p.Cursor != "" {
			prefix, number, ok := strings.Cut(p.Cursor, ":")
			if !ok || prefix != revision {
				return sqliteguard.ErrConflict
			}
			index, err = strconv.ParseUint(number, 10, 64)
			if err != nil || strconv.FormatUint(index, 10) != number {
				return sqliteguard.ErrConflict
			}
		}
		if index > uint64(len(views)) {
			return sqliteguard.ErrConflict
		}
		if index == uint64(len(views)) {
			return nil
		}
		out.Sources = []public.MaintenanceSource{views[index].Source}
		out.SnapshotID = views[index].View
		if index+1 < uint64(len(views)) {
			out.NextCursor = revision + ":" + strconv.FormatUint(index+1, 10)
		}
		return nil
	})
	return out, err
}
func (s *SQLiteStore) operateM0Provider(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint, owner *sqliteguard.Owner) (public.MaintenanceResult, error) {
	out := providerM0Empty(p, state)
	if owner == nil || state.Plan.Maintenance == nil {
		return out, sqliteguard.ErrConflict
	}
	local, err := decodeLocalMaintenancePlan(state.Plan.Maintenance.Payload, true)
	if err != nil {
		return out, err
	}
	if method == public.MethodMaintenanceProgress {
		if p.Mode == "prepare" {
			command, e := prepareM0ProviderCommand(local, state, p, heads)
			out.Commands = []public.MaintenanceCommand{command}
			out.SnapshotRequired = true
			for _, source := range state.Plan.Maintenance.Sources {
				out.RequiredSources = append(out.RequiredSources, source.SourceID)
			}
			return out, e
		}
		if p.Mode != "apply" || len(p.Commands) != 1 {
			return out, sqliteguard.ErrConflict
		}
		out.Payload, err = applyM0ProviderEvidence(ctx, c, state, p.Commands[0])
		return out, err
	}
	query, err := decodeLocalMaintenanceQuery(p.Payload, method)
	if err != nil {
		return out, err
	}
	source, err := providerM0Source(state, "provider:"+query.SourceIdentity)
	if err != nil {
		return out, err
	}
	own, e := providerM0OwnSource(state)
	if e != nil {
		return out, e
	}
	if source.SourceID != own.SourceID || source.Identity != own.Identity {
		return out, sqliteguard.ErrConflict
	}
	head, err := providerM0Head(heads, source.SourceID)
	if err != nil {
		return out, err
	}
	if method == public.MethodMaintenanceSnapshot {
		tables, e := providerM0Tables(ctx, c)
		if e != nil {
			return out, e
		}
		artifact, e := owner.SnapshotArtifactOn(ctx, c, state, tables, p.OperationID)
		if e != nil {
			return out, e
		}
		info, e := os.Stat(artifact.Path)
		if e != nil {
			return out, e
		}
		size := info.Size()
		if size < 0 {
			return out, sqliteguard.ErrConflict
		}
		header := public.MaintenanceArtifact{ArtifactID: "m0p:" + providerM0Hash([]string{p.OperationID, artifact.Digest}), SourceID: source.SourceID, SourceIdentity: source.Identity, Format: "sqlite-image-v1", SchemaDigest: source.SchemaDigest, LogicalDigest: artifact.Fingerprint, ContentDigest: artifact.Digest, SizeBytes: uint64(size)}
		chunk, e := artifact.ReadChunk(ctx, header, 0, p.MaxBytes)
		if e != nil {
			return out, e
		}
		exported := providerM0Export(p, source, head, "snapshot", p.Payload)
		exported.ArtifactID = header.ArtifactID
		exported.ArtifactDigest = header.ContentDigest
		imageID := providerM0Image(exported)
		exported.SnapshotID = providerM0View(source.SourceID, "image", imageID)
		exported.DatasetDigest = providerM0Hash([]any{1, source.SourceID, "image", imageID, header.ArtifactID, header.ContentDigest, head})
		out.SnapshotID = exported.SnapshotID
		out.Artifacts = []public.MaintenanceArtifact{chunk}
		out.Exports = []public.MaintenanceExport{exported}
		return out, nil
	}
	artifact, origin, err := s.loadM0ProviderImage(ctx, c, state, p.SnapshotID)
	if err != nil {
		return out, err
	}
	if _, err = artifact.ReadChunk(ctx, origin.Artifacts[0], 0, 1); err != nil {
		return out, err
	}
	err = providerM0Read(ctx, artifact.Path, func(imageConn *sql.Conn) error {
		imageID := providerM0Image(origin.Exports[0])
		tag := "data"
		if query.Selection == "session-proof" {
			tag = "session-proof"
		}
		if p.SnapshotID != providerM0View(source.SourceID, tag, imageID) {
			return sqliteguard.ErrConflict
		}
		first := uint64(0)
		if p.Cursor != "" {
			first, err = strconv.ParseUint(p.Cursor, 10, 64)
			if err != nil || strconv.FormatUint(first, 10) != p.Cursor {
				return sqliteguard.ErrConflict
			}
		}
		var payload public.MaintenancePayload
		var total, end uint64
		var commitment string
		if tag == "data" {
			pages, e := providerM0Rows(ctx, imageConn, local, p.SnapshotID)
			if e != nil {
				return e
			}
			records := []localMaintenanceRecord{}
			for _, page := range pages {
				var result localMaintenanceResult
				var batch localMaintenanceBatch
				if e = decodeLocalMaintenanceObject(page.Data, &result); e != nil {
					return e
				}
				if e = decodeLocalMaintenanceObject(result.OriginalResult, &batch); e != nil {
					return e
				}
				records = append(records, batch.Records...)
			}
			total = uint64(len(records))
			commitment = providerM0Hash(records)
			if commitment != head.ExportDigest || first > total {
				return sqliteguard.ErrConflict
			}
			end = min(first+p.Limit, total)
			payload, err = providerM0Result("source-batch-v1", localMaintenanceBatch{Version: 1, SourceIdentity: source.Identity, SnapshotID: p.SnapshotID, BatchID: "m0b:" + providerM0Hash([]any{p.SnapshotID, first, commitment}), Ordinal: first, Records: records[first:end], SourceDigest: commitment})
			if err == nil {
				err = local.ValidateM0Payload(payload)
			}
		} else {
			if e := checkM0ProviderProofImage(ctx, imageConn, owner, state); e != nil {
				return e
			}
			pages, e := providerM0ProofRows(ctx, imageConn, state)
			if e != nil {
				return e
			}
			rows, e := providerM0NeutralRows(pages)
			if e != nil {
				return e
			}
			total = uint64(len(rows.Records))
			commitment = providerM0Hash(rows)
			if first > total {
				return sqliteguard.ErrConflict
			}
			end = min(first+p.Limit, total)
			page := rows
			page.RecordIDs = rows.RecordIDs[first:end]
			page.RecordFormats = rows.RecordFormats[first:end]
			page.Ordinals = rows.Ordinals[first:end]
			page.Records = rows.Records[first:end]
			payload, err = maintenance.EncodeSourceRows(page)
		}
		if err != nil {
			return err
		}
		exported := providerM0Export(p, source, head, "records", payload)
		exported.FirstOrdinal = first
		exported.RecordCount = end - first
		exported.TotalRecords = total
		exported.Complete = end == total
		exported.DatasetDigest = providerM0Hash([]any{1, source.SourceID, tag, imageID, commitment})
		out.SnapshotID = p.SnapshotID
		out.Exports = []public.MaintenanceExport{exported}
		if !exported.Complete {
			out.NextCursor = strconv.FormatUint(end, 10)
		}
		return nil
	})
	return out, err
}
