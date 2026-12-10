package admissionstore

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
)

// MaintenanceInventory retains one read-only capture. Pages never re-query a
// live store; the native source owner binds the capture to its frozen image.
// It supplies data only, with no admission, recovery or acknowledgment authority.
type MaintenanceInventory struct {
	sourceID, schemaDigest, datasetDigest string
	clear                                 bool
	records                               []maintenanceInventoryRecord
}
type maintenanceInventoryRecord struct {
	format, id string
	original   []byte
}
type maintenanceInventoryTable struct {
	Name    string                    `json:"name"`
	Schema  string                    `json:"schema"`
	Objects []maintenanceSchemaObject `json:"objects"`
	Columns []string                  `json:"columns"`
	Rows    [][]json.RawMessage       `json:"rows"`
}

var maintenanceRecordFormats = map[string]string{
	"_dispatch_admission_meta":                 "admission-meta-v1",
	"dispatch_admissions":                      "admission-row-v1",
	"dispatch_enqueue_submissions":             "submission-row-v1",
	"dispatch_enqueue_attempts":                "attempt-row-v1",
	"dispatch_admission_session_fences":        "session-fence-row-v1",
	"dispatch_admission_recoveries":            "recovery-row-v1",
	"dispatch_provider_evidence":               "provider-evidence-row-v1",
	"dispatch_preparations":                    "preparation-row-v1",
	"dispatch_provider_handles":                "provider-handle-row-v1",
	"dispatch_scheduler_capacity":              "scheduler-capacity-row-v1",
	"dispatch_placement_terminal_observations": "placement-terminal-observation-row-v1",
}

// CaptureMaintenanceInventory is the sole production consumer of the approved
// migration export. The source ID comes from the native owner's frozen registry;
// it is never a SQL/table selector. Original nested command bytes remain bytes.
func (s *Store) CaptureMaintenanceInventory(ctx context.Context, sourceID string) (*MaintenanceInventory, error) {
	if _, err := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: sourceID, Representation: "rows"}); err != nil {
		return nil, ErrConflict
	}
	raw, err := s.ExportForMaintenance(ctx)
	if err != nil {
		return nil, err
	}
	var dump struct {
		Version int                         `json:"version"`
		Tables  []maintenanceInventoryTable `json:"tables"`
		Clear   bool                        `json:"preconditions_clear"`
	}
	// This is a trusted native export, not an unbounded transport frame. Each
	// resulting page is separately checked against the public payload bound.
	if err = jsonstrict.Decode(raw, &dump, jsonstrict.WithMaxBytes(len(raw)), jsonstrict.WithMaxDepth(32)); err != nil {
		return nil, err
	}
	if dump.Version != 1 || len(dump.Tables) == 0 {
		return nil, ErrConflict
	}
	out := &MaintenanceInventory{sourceID: sourceID, datasetDigest: public.MaintenanceBytesDigest(raw), clear: dump.Clear}
	schema := []struct {
		Name, Definition string
		Columns          []string
		Objects          []maintenanceSchemaObject
	}{}
	seenTables, seenRecords := map[string]bool{}, map[string]bool{}
	for _, table := range dump.Tables {
		format, known := maintenanceRecordFormats[table.Name]
		if !known || seenTables[table.Name] || table.Schema == "" || len(table.Columns) == 0 {
			return nil, ErrConflict
		}
		seenTables[table.Name] = true
		schema = append(schema, struct {
			Name, Definition string
			Columns          []string
			Objects          []maintenanceSchemaObject
		}{table.Name, table.Schema, table.Columns, table.Objects})
		seenColumns := map[string]bool{}
		for _, name := range table.Columns {
			if name == "" || seenColumns[name] {
				return nil, ErrConflict
			}
			seenColumns[name] = true
		}
		for _, row := range table.Rows {
			if len(row) != len(table.Columns) {
				return nil, ErrConflict
			}
			object := make(map[string]json.RawMessage, len(row))
			for i, value := range row {
				object[table.Columns[i]] = value
			}
			original, err := json.Marshal(object)
			if err != nil {
				return nil, err
			}
			id := format + ":" + public.MaintenanceBytesDigest(original)
			if seenRecords[id] {
				return nil, ErrConflict
			}
			seenRecords[id] = true
			out.records = append(out.records, maintenanceInventoryRecord{format, id, original})
		}
	}
	schemaBytes, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	out.schemaDigest = public.MaintenanceBytesDigest(schemaBytes)
	return out, nil
}
func (i *MaintenanceInventory) Facts() (schemaDigest, datasetDigest string, total uint64, preconditionsClear bool) {
	return i.schemaDigest, i.datasetDigest, uint64(len(i.records)), i.clear
}
func (i *MaintenanceInventory) Page(first, limit uint64) (public.MaintenancePayload, error) {
	total := uint64(len(i.records))
	if limit == 0 || limit > 64 || first > total {
		return public.MaintenancePayload{}, ErrConflict
	}
	count := min(limit, total-first)
	page := maintenance.SourceRows{Version: 1, SourceID: i.sourceID, SchemaDigest: i.schemaDigest, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	for offset, record := range i.records[first : first+count] {
		page.RecordFormats = append(page.RecordFormats, record.format)
		page.RecordIDs = append(page.RecordIDs, record.id)
		page.Ordinals = append(page.Ordinals, first+uint64(offset))
		page.Records = append(page.Records, record.original)
	}
	return maintenance.EncodeSourceRows(page)
}
