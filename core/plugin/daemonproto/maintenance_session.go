package daemonproto

// MaintenanceVersion identifies the closed administrative session protocol.
// It is not a runtime capability or permission to change an owner.
const MaintenanceVersion = 1

const (
	MethodMaintenanceSessionBegin    = "maintenance_session_begin"
	MethodMaintenanceSessionResume   = "maintenance_session_resume"
	MethodMaintenanceSessionState    = "maintenance_session_state"
	MethodMaintenanceSourceInventory = "maintenance_source_inventory"
	MethodMaintenanceSnapshot        = "maintenance_snapshot"
	MethodMaintenanceProgress        = "maintenance_progress"
)

func MaintenanceMethods() []string {
	return []string{MethodMaintenanceSessionBegin, MethodMaintenanceSessionResume, MethodMaintenanceSessionState, MethodMaintenanceSourceInventory, MethodMaintenanceSnapshot, MethodMaintenanceProgress}
}

type MaintenanceTarget struct {
	OwnerID string `json:"owner_id"`
	StoreID string `json:"store_id"`
	Root    string `json:"root"`
}
type MaintenancePlanRef struct {
	PlanID         string `json:"plan_id"`
	ManifestDigest string `json:"manifest_digest"`
	Digest         string `json:"digest"`
}
type MaintenancePayload struct {
	Format string `json:"format"`
	Digest string `json:"digest"`
	Data   []byte `json:"data"`
}
type MaintenanceSession struct {
	Target      MaintenanceTarget  `json:"target"`
	Plan        MaintenancePlanRef `json:"plan"`
	SessionID   string             `json:"session_id"`
	Epoch       string             `json:"epoch"`
	PrincipalID string             `json:"principal_id"`
}
type MaintenanceSource struct {
	SourceID           string             `json:"source_id"`
	OwnerID            string             `json:"owner_id"`
	StoreID            string             `json:"store_id"`
	Root               string             `json:"root"`
	Aliases            []string           `json:"aliases"`
	Identity           string             `json:"identity"`
	SchemaDigest       string             `json:"schema_digest"`
	LogicalDigest      string             `json:"logical_digest"`
	ExportDigest       string             `json:"export_digest"`
	PreconditionsClear bool               `json:"preconditions_clear"`
	PreconditionDigest string             `json:"precondition_digest"`
	InventoryRequest   MaintenancePayload `json:"inventory_request"`
	SnapshotRequest    MaintenancePayload `json:"snapshot_request"`
	Payload            MaintenancePayload `json:"payload"`
}
type MaintenanceArtifact struct {
	ArtifactID     string `json:"artifact_id"`
	SourceID       string `json:"source_id"`
	SourceIdentity string `json:"source_identity"`
	Format         string `json:"format"`
	SchemaDigest   string `json:"schema_digest"`
	LogicalDigest  string `json:"logical_digest"`
	ContentDigest  string `json:"content_digest"`
	SizeBytes      uint64 `json:"size_bytes"`
	Offset         uint64 `json:"offset"`
	Data           []byte `json:"data"`
	Complete       bool   `json:"complete"`
}
type MaintenanceReceipt struct {
	ReceiptID         string                  `json:"receipt_id"`
	OperationID       string                  `json:"operation_id"`
	CommandDigest     string                  `json:"command_digest"`
	Epoch             string                  `json:"epoch"`
	AcknowledgedAt    string                  `json:"acknowledged_at"`
	PayloadDigest     string                  `json:"payload_digest"`
	ResultDigest      string                  `json:"result_digest"`
	BeforeCheckpoints []MaintenanceCheckpoint `json:"before_checkpoints"`
	AfterCheckpoints  []MaintenanceCheckpoint `json:"after_checkpoints"`
}
type MaintenanceCheckpoint struct {
	Target         MaintenanceTarget  `json:"target"`
	Plan           MaintenancePlanRef `json:"plan"`
	SourceID       string             `json:"source_id"`
	SourceIdentity string             `json:"source_identity"`
	Sequence       uint64             `json:"sequence"`
	Digest         string             `json:"digest"`
	ParentDigest   string             `json:"parent_digest"`
	SourceDigest   string             `json:"source_digest"`
	ExportDigest   string             `json:"export_digest"`
	SchemaDigest   string             `json:"schema_digest"`
	CauseReceiptID string             `json:"cause_receipt_id"`
}
type MaintenanceExport struct {
	Issuer         MaintenanceTarget     `json:"issuer"`
	PlanID         string                `json:"plan_id"`
	ManifestDigest string                `json:"manifest_digest"`
	SourceID       string                `json:"source_id"`
	SourceIdentity string                `json:"source_identity"`
	SnapshotID     string                `json:"snapshot_id"`
	Kind           string                `json:"kind"`
	DatasetDigest  string                `json:"dataset_digest"`
	FirstOrdinal   uint64                `json:"first_ordinal"`
	RecordCount    uint64                `json:"record_count"`
	TotalRecords   uint64                `json:"total_records"`
	Complete       bool                  `json:"complete"`
	ArtifactID     string                `json:"artifact_id"`
	ArtifactDigest string                `json:"artifact_digest"`
	Checkpoint     MaintenanceCheckpoint `json:"checkpoint"`
	Payload        MaintenancePayload    `json:"payload"`
}
type MaintenanceCommand struct {
	Target              MaintenanceTarget       `json:"target"`
	Plan                MaintenancePlanRef      `json:"plan"`
	SessionID           string                  `json:"session_id"`
	PrincipalID         string                  `json:"principal_id"`
	CommandID           string                  `json:"command_id"`
	OperationID         string                  `json:"operation_id"`
	InputExportIDs      []string                `json:"input_export_ids"`
	InputDigest         string                  `json:"input_digest"`
	ExpectedCheckpoints []MaintenanceCheckpoint `json:"expected_checkpoints"`
	Payload             MaintenancePayload      `json:"payload"`
	Digest              string                  `json:"digest"`
}

// MaintenanceRequest has six closed presence profiles selected by the method.
// Encoders reject nonzero foreign fields; decoders reject their presence even
// when zero. A decoded reference never grants effect authority by itself.
type MaintenanceRequest struct {
	Version     int                  `json:"version"`
	Session     MaintenanceSession   `json:"session"`
	OperationID string               `json:"operation_id"`
	Sources     []MaintenanceSource  `json:"sources,omitempty"`
	Targets     []MaintenanceTarget  `json:"targets,omitempty"`
	Payload     MaintenancePayload   `json:"payload,omitempty"`
	Prepare     bool                 `json:"prepare,omitempty"`
	Cursor      string               `json:"cursor,omitempty"`
	Limit       uint64               `json:"limit,omitempty"`
	SnapshotID  string               `json:"snapshot_id,omitempty"`
	ArtifactID  string               `json:"artifact_id,omitempty"`
	Offset      uint64               `json:"offset,omitempty"`
	MaxBytes    uint64               `json:"max_bytes,omitempty"`
	Mode        string               `json:"mode,omitempty"`
	Inputs      []MaintenanceExport  `json:"inputs,omitempty"`
	Commands    []MaintenanceCommand `json:"commands,omitempty"`
}
type MaintenanceResult struct {
	Version          int                     `json:"version"`
	Session          MaintenanceSession      `json:"session"`
	Phase            string                  `json:"phase"`
	Prepared         bool                    `json:"prepared"`
	SnapshotID       string                  `json:"snapshot_id"`
	NextCursor       string                  `json:"next_cursor"`
	Sources          []MaintenanceSource     `json:"sources"`
	Receipts         []MaintenanceReceipt    `json:"receipts"`
	Checkpoints      []MaintenanceCheckpoint `json:"checkpoints"`
	Commands         []MaintenanceCommand    `json:"commands"`
	RequiredSources  []string                `json:"required_sources"`
	SnapshotRequired bool                    `json:"snapshot_required"`
	Artifacts        []MaintenanceArtifact   `json:"artifacts"`
	Exports          []MaintenanceExport     `json:"exports"`
	Payload          MaintenancePayload      `json:"payload"`
}
type MaintenanceErrorDetails struct {
	ErrorKind   string `json:"error_kind"`
	Method      string `json:"method"`
	OperationID string `json:"operation_id"`
	SessionID   string `json:"session_id"`
}
