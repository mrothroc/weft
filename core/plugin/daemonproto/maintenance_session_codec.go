package daemonproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
)

const maintenanceMaxInteger = uint64(1<<53 - 1)

func MaintenanceBytesDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func maintenanceFields(method string) []string {
	common := []string{"version", "session", "operation_id"}
	switch method {
	case MethodMaintenanceSessionBegin:
		return append(common, "sources", "targets", "payload")
	case MethodMaintenanceSessionResume:
		return append(common, "payload")
	case MethodMaintenanceSessionState:
		return append(common, "sources", "targets", "prepare", "cursor", "limit", "payload")
	case MethodMaintenanceSourceInventory:
		return append(common, "snapshot_id", "cursor", "limit", "payload")
	case MethodMaintenanceSnapshot:
		return append(common, "artifact_id", "offset", "max_bytes", "payload")
	case MethodMaintenanceProgress:
		return append(common, "mode", "inputs", "commands")
	default:
		return nil
	}
}

func maintenanceID(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= 512
}
func maintenanceRoot(s string) bool {
	return len(s) <= 4096 && filepath.IsAbs(s) && filepath.Clean(s) == s
}
func maintenanceDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
func maintenanceEpoch(s string, zero bool) bool {
	n, e := strconv.ParseInt(s, 10, 64)
	return e == nil && n >= 0 && (n != 0 || zero) && strconv.FormatInt(n, 10) == s
}
func maintenanceFormat(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-', c == '.':
		default:
			return false
		}
	}
	return true
}

// Presence and canonical primitive spelling are checked on the original frame,
// before assigning its closed typed value. In particular base64 CR/LF and JSON
// exponent/decimal spellings cannot be normalized into an accepted command.
func maintenancePresence(v any, t reflect.Type, fields []string) bool {
	if v == nil {
		return false
	}
	if t == reflect.TypeFor[[]byte]() {
		s, ok := v.(string)
		if !ok {
			return false
		}
		b, e := base64.StdEncoding.DecodeString(s)
		return e == nil && len(b) <= 1<<20 && base64.StdEncoding.EncodeToString(b) == s
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := v.(map[string]any)
		if !ok {
			return false
		}
		allowed := map[string]bool{}
		for _, f := range reflect.VisibleFields(t) {
			if !f.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if fields != nil && !slices.Contains(fields, name) {
				continue
			}
			allowed[name] = true
			child, ok := obj[name]
			if !ok || !maintenancePresence(child, f.Type, nil) {
				return false
			}
		}
		for name := range obj {
			if !allowed[name] {
				return false
			}
		}
	case reflect.Slice:
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, item := range a {
			if !maintenancePresence(item, t.Elem(), nil) {
				return false
			}
		}
	case reflect.Uint64, reflect.Int:
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		x, e := strconv.ParseUint(n.String(), 10, 64)
		if e != nil || x > maintenanceMaxInteger || strconv.FormatUint(x, 10) != n.String() {
			return false
		}
	}
	return true
}
func maintenanceDecode(raw []byte, out any, fields []string) error {
	if err := jsonstrict.Decode(raw, out, jsonstrict.WithMaxDepth(32)); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var obj any
	if err := d.Decode(&obj); err != nil {
		return err
	}
	if !maintenancePresence(obj, reflect.TypeOf(out).Elem(), fields) || !maintenanceValue(reflect.ValueOf(out).Elem()) {
		return Error("INVALID_PARAMS", "invalid maintenance shape")
	}
	return nil
}
func maintenanceValue(v reflect.Value) bool {
	switch x := v.Interface().(type) {
	case MaintenanceTarget:
		if !maintenanceID(x.OwnerID) || !maintenanceID(x.StoreID) || !maintenanceRoot(x.Root) {
			return false
		}
	case MaintenancePlanRef:
		if !maintenanceID(x.PlanID) || !maintenanceDigest(x.ManifestDigest) || !maintenanceDigest(x.Digest) {
			return false
		}
	case MaintenancePayload:
		if !maintenanceFormat(x.Format) || len(x.Data) > 1<<20 || x.Data == nil || x.Digest != MaintenanceBytesDigest(x.Data) {
			return false
		}
	case MaintenanceSession:
		if !maintenanceID(x.SessionID) || !maintenanceEpoch(x.Epoch, true) || (x.PrincipalID != "" && !maintenanceID(x.PrincipalID)) {
			return false
		}
	case MaintenanceSource:
		if !maintenanceID(x.SourceID) || !maintenanceID(x.OwnerID) || !maintenanceID(x.StoreID) || !maintenanceRoot(x.Root) || !maintenanceID(x.Identity) || !maintenanceDigest(x.SchemaDigest) || !maintenanceDigest(x.LogicalDigest) || !maintenanceDigest(x.ExportDigest) || !maintenanceDigest(x.PreconditionDigest) || len(x.Payload.Data) > 4096 || len(x.InventoryRequest.Data) > 4096 || len(x.SnapshotRequest.Data) > 4096 {
			return false
		}
		for i, a := range x.Aliases {
			if !maintenanceRoot(a) || i > 0 && x.Aliases[i-1] >= a {
				return false
			}
		}
	case MaintenanceArtifact:
		if !maintenanceID(x.ArtifactID) || !maintenanceID(x.SourceID) || !maintenanceID(x.SourceIdentity) || !maintenanceFormat(x.Format) || !maintenanceDigest(x.SchemaDigest) || !maintenanceDigest(x.LogicalDigest) || !maintenanceDigest(x.ContentDigest) || x.Offset > x.SizeBytes || uint64(len(x.Data)) > x.SizeBytes-x.Offset || x.Complete != (x.Offset+uint64(len(x.Data)) == x.SizeBytes) || !x.Complete && len(x.Data) == 0 {
			return false
		}
	case MaintenanceReceipt:
		at, e := timefmt.Parse(x.AcknowledgedAt)
		if !maintenanceID(x.ReceiptID) || !maintenanceID(x.OperationID) || !maintenanceEpoch(x.Epoch, false) || e != nil || timefmt.Format(at) != x.AcknowledgedAt || !maintenanceDigest(x.CommandDigest) || !maintenanceDigest(x.PayloadDigest) || !maintenanceDigest(x.ResultDigest) || len(x.AfterCheckpoints) == 0 {
			return false
		}
	case MaintenanceCheckpoint:
		if !maintenanceID(x.SourceID) || !maintenanceID(x.SourceIdentity) || !maintenanceID(x.CauseReceiptID) || !maintenanceDigest(x.Digest) || !maintenanceDigest(x.SourceDigest) || !maintenanceDigest(x.ExportDigest) || !maintenanceDigest(x.SchemaDigest) || x.Sequence == 0 && x.ParentDigest != "" || x.Sequence != 0 && !maintenanceDigest(x.ParentDigest) {
			return false
		}
		actual, e := MaintenanceCheckpointDigest(x)
		if e != nil || actual != x.Digest {
			return false
		}
	case MaintenanceExport:
		if !maintenanceID(x.PlanID) || !maintenanceDigest(x.ManifestDigest) || !maintenanceID(x.SourceID) || !maintenanceID(x.SourceIdentity) || !maintenanceID(x.SnapshotID) || !maintenanceDigest(x.DatasetDigest) {
			return false
		}
		switch x.Kind {
		case "records":
			if x.ArtifactID != "" || x.ArtifactDigest != "" || x.FirstOrdinal > x.TotalRecords || x.RecordCount > x.TotalRecords-x.FirstOrdinal || x.Complete != (x.FirstOrdinal+x.RecordCount == x.TotalRecords) {
				return false
			}
		case "snapshot":
			if !maintenanceID(x.ArtifactID) || !maintenanceDigest(x.ArtifactDigest) || x.FirstOrdinal != 0 || x.RecordCount != 0 || x.TotalRecords != 0 || !x.Complete {
				return false
			}
		default:
			return false
		}
	case MaintenanceCommand:
		if !maintenanceID(x.SessionID) || !maintenanceID(x.PrincipalID) || !maintenanceID(x.CommandID) || !maintenanceID(x.OperationID) || !maintenanceDigest(x.InputDigest) || !maintenanceDigest(x.Digest) || len(x.ExpectedCheckpoints) == 0 {
			return false
		}
		actual, e := MaintenancePreparedCommandDigest(x)
		if e != nil || actual != x.Digest {
			return false
		}
		for _, id := range x.InputExportIDs {
			if !maintenanceID(id) {
				return false
			}
		}
	case MaintenanceRequest:
		// Selected fields are validated separately; omitted fields have zero values.
		return x.Version == 1 && maintenanceValue(reflect.ValueOf(x.Session))
	case MaintenanceResult:
		if x.Version != 1 || !slices.Contains([]string{"available", "maintenance", "staging", "ready", "active", "retired", "blocked"}, x.Phase) || len(x.Receipts) > 1 || len(x.Commands) > 1 || len(x.Artifacts) > 1 || len(x.Sources) > 64 || len(x.Exports) > 64 || len(x.NextCursor) > 4096 || len(x.SnapshotID) > 512 {
			return false
		}
		for _, id := range x.RequiredSources {
			if !maintenanceID(id) {
				return false
			}
		}
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !maintenanceValue(v.Field(i)) {
				return false
			}
		}
	case reflect.Slice:
		if v.IsNil() {
			return false
		}
		if v.Type() == reflect.TypeFor[[]byte]() {
			return v.Len() <= 1<<20
		}
		for i := 0; i < v.Len(); i++ {
			if !maintenanceValue(v.Index(i)) {
				return false
			}
		}
	case reflect.Uint64:
		return v.Uint() <= maintenanceMaxInteger
	}
	return true
}

func DecodeMaintenanceParams(method string, raw json.RawMessage) (p MaintenanceRequest, err error) {
	fields := maintenanceFields(method)
	if fields == nil {
		return p, Error("METHOD_NOT_SUPPORTED", "unsupported maintenance method")
	}
	if e := maintenanceDecode(raw, &p, fields); e != nil {
		return p, MaintenanceError("INVALID_PARAMS", "maintenance_shape", method, "", "")
	}
	rv := reflect.ValueOf(p)
	for _, name := range fields {
		for _, f := range reflect.VisibleFields(rv.Type()) {
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if tag == name && !maintenanceValue(rv.FieldByIndex(f.Index)) {
				return p, MaintenanceError("INVALID_PARAMS", "maintenance_shape", method, p.OperationID, p.Session.SessionID)
			}
		}
	}
	if !maintenanceRequestProfile(method, p) {
		return p, MaintenanceError("INVALID_PARAMS", "maintenance_shape", method, p.OperationID, p.Session.SessionID)
	}
	return p, nil
}
func maintenanceRequestProfile(method string, p MaintenanceRequest) bool {
	positive := maintenanceEpoch(p.Session.Epoch, false) && maintenanceID(p.Session.PrincipalID)
	switch method {
	case MethodMaintenanceSessionBegin:
		return p.Session.Epoch == "0" && maintenanceID(p.Session.PrincipalID) && maintenanceID(p.OperationID) && len(p.Sources) > 0 && len(p.Targets) > 0
	case MethodMaintenanceSessionResume:
		return positive && maintenanceID(p.OperationID)
	case MethodMaintenanceSessionState:
		return (p.OperationID == "" || maintenanceID(p.OperationID)) && p.Limit > 0 && p.Limit <= 64 && len(p.Cursor) <= 4096 && (!p.Prepare || p.Session.Epoch == "0" && p.OperationID == "") && (p.Prepare || p.Payload.Format == "maintenance-state-v1" && len(p.Payload.Data) == 0)
	case MethodMaintenanceSourceInventory:
		return positive && p.OperationID == "" && maintenanceID(p.SnapshotID) && p.Limit > 0 && p.Limit <= 64 && len(p.Cursor) <= 4096
	case MethodMaintenanceSnapshot:
		return positive && maintenanceID(p.OperationID) && (p.ArtifactID == "" && p.Offset == 0 || maintenanceID(p.ArtifactID)) && p.MaxBytes > 0 && p.MaxBytes <= 1<<20
	case MethodMaintenanceProgress:
		if !positive || !maintenanceID(p.OperationID) {
			return false
		}
		if p.Mode == "prepare" {
			return len(p.Commands) == 0
		}
		return p.Mode == "apply" && len(p.Inputs) == 0 && len(p.Commands) == 1 && p.OperationID == p.Commands[0].OperationID
	default:
		return false
	}
}
func EncodeMaintenanceParams(method string, p MaintenanceRequest) (json.RawMessage, error) {
	fields := maintenanceFields(method)
	if fields == nil {
		return nil, Error("INVALID_PARAMS", "unknown maintenance method")
	}
	value := reflect.ValueOf(p)
	obj := map[string]any{}
	for _, f := range reflect.VisibleFields(value.Type()) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		fv := value.FieldByIndex(f.Index)
		if slices.Contains(fields, name) {
			obj[name] = fv.Interface()
		} else if !fv.IsZero() {
			return nil, MaintenanceError("INVALID_PARAMS", "maintenance_shape", method, p.OperationID, p.Session.SessionID)
		}
	}
	raw, e := json.Marshal(obj)
	if e != nil {
		return nil, e
	}
	if _, e = DecodeMaintenanceParams(method, raw); e != nil {
		return nil, e
	}
	return raw, nil
}

func DecodeMaintenanceResult(method string, raw json.RawMessage) (p MaintenanceResult, err error) {
	if maintenanceFields(method) == nil {
		return p, Error("METHOD_NOT_SUPPORTED", "unsupported maintenance method")
	}
	if e := maintenanceDecode(raw, &p, nil); e != nil {
		return p, MaintenanceError("INVALID_PARAMS", "maintenance_shape", method, "", "")
	}
	empty := len(p.Sources) == 0 && p.NextCursor == "" && len(p.Commands) == 0 && len(p.RequiredSources) == 0 && len(p.Artifacts) == 0 && len(p.Exports) == 0 && !p.SnapshotRequired
	switch method {
	case MethodMaintenanceSessionBegin, MethodMaintenanceSessionResume:
		if !empty || p.SnapshotID != "" || p.Prepared || len(p.Receipts) != 1 || !maintenanceEpoch(p.Session.Epoch, false) || !maintenanceID(p.Session.PrincipalID) {
			return p, Error("INVALID_PARAMS", "invalid session result")
		}
	case MethodMaintenanceSessionState:
		if p.Prepared && (p.Phase != "available" || p.Session.Epoch != "0" || len(p.Receipts) != 0) {
			return p, Error("INVALID_PARAMS", "invalid preparation result")
		}
	case MethodMaintenanceSourceInventory:
		if p.Prepared || !maintenanceID(p.SnapshotID) || len(p.Receipts) != 0 || len(p.Commands) != 0 || len(p.Artifacts) != 0 || len(p.RequiredSources) != 0 || p.SnapshotRequired {
			return p, Error("INVALID_PARAMS", "invalid inventory result")
		}
	case MethodMaintenanceSnapshot:
		if p.Prepared || !maintenanceID(p.SnapshotID) || len(p.Artifacts) != 1 || len(p.Receipts) != 1 || len(p.Exports) != 1 || p.Exports[0].Kind != "snapshot" || len(p.Sources) != 0 || p.NextCursor != "" || len(p.Commands) != 0 || len(p.RequiredSources) != 0 || p.SnapshotRequired {
			return p, Error("INVALID_PARAMS", "invalid snapshot result")
		}
	case MethodMaintenanceProgress:
		if p.Prepared || p.SnapshotID != "" || p.NextCursor != "" || len(p.Sources) != 0 || len(p.Artifacts) != 0 || len(p.Exports) != 0 || len(p.Receipts) != 1 {
			return p, Error("INVALID_PARAMS", "invalid progress result")
		}
	}
	return p, nil
}
func EncodeMaintenanceResult(method string, p MaintenanceResult) (json.RawMessage, error) {
	raw, e := json.Marshal(p)
	if e != nil {
		return nil, e
	}
	if _, e = DecodeMaintenanceResult(method, raw); e != nil {
		return nil, e
	}
	return raw, nil
}

func DecodeMaintenanceResponse(method string, request MaintenanceRequest, raw json.RawMessage) (MaintenanceResult, error) {
	var zero MaintenanceResult
	if _, err := EncodeMaintenanceParams(method, request); err != nil {
		return zero, err
	}
	r, err := DecodeMaintenanceResult(method, raw)
	if err != nil {
		return zero, err
	}
	a, b := request.Session, r.Session
	valid := a.Target == b.Target && a.SessionID == b.SessionID && a.Plan == b.Plan
	if method == MethodMaintenanceSessionState && request.Prepare {
		valid = a.Target == b.Target && a.SessionID == b.SessionID && a.Plan.PlanID == b.Plan.PlanID && a.Plan.ManifestDigest == b.Plan.ManifestDigest && b.Plan.Digest == r.Payload.Digest && r.Prepared
	}
	if a.PrincipalID != "" {
		valid = valid && a.PrincipalID == b.PrincipalID
	}
	switch method {
	case MethodMaintenanceSessionBegin, MethodMaintenanceSessionResume:
		valid = valid && len(r.Receipts) == 1 && r.Receipts[0].OperationID == request.OperationID && r.Receipts[0].PayloadDigest == r.Payload.Digest
		expected, parseErr := strconv.ParseInt(a.Epoch, 10, 64)
		valid = valid && parseErr == nil && expected < int64(^uint64(0)>>1) && b.Epoch == strconv.FormatInt(expected+1, 10) && r.Receipts[0].Epoch == b.Epoch
	case MethodMaintenanceSessionState:
		valid = valid && r.Prepared == request.Prepare && uint64(len(r.Sources)) <= request.Limit
	default:
		valid = valid && a.Epoch == b.Epoch
	}
	if method == MethodMaintenanceSourceInventory {
		valid = valid && r.SnapshotID == request.SnapshotID && uint64(len(r.Sources)) <= request.Limit && uint64(len(r.Exports)) <= request.Limit
	}
	if (method == MethodMaintenanceProgress || method == MethodMaintenanceSnapshot) && len(r.Receipts) == 1 {
		valid = valid && r.Receipts[0].OperationID == request.OperationID && r.Receipts[0].PayloadDigest == r.Payload.Digest
	}
	if !valid {
		return zero, MaintenanceError("INVALID_PARAMS", "maintenance_shape", method, request.OperationID, request.Session.SessionID)
	}
	return r, nil
}

var maintenanceRefusals = map[string][]string{
	"INVALID_PARAMS":       {"maintenance_json", "maintenance_shape", "maintenance_payload_digest", "maintenance_command_digest", "maintenance_limit", "maintenance_cursor_invalid", "maintenance_owner_payload", "maintenance_command_invalid"},
	"METHOD_NOT_SUPPORTED": {"maintenance_unsupported", "maintenance_version_unsupported", "maintenance_profile_unsupported", "maintenance_schema_unsupported", "maintenance_transport_unsupported", "maintenance_checkpoint_atomicity_required"},
	"UNAUTHORIZED":         {"maintenance_operator_required"},
	"FORBIDDEN":            {"maintenance_owner_mismatch", "maintenance_principal_mismatch"},
	"NOT_FOUND":            {"maintenance_store_absent", "maintenance_session_absent", "maintenance_artifact_absent"},
	"CONFLICT":             {"maintenance_plan_conflict", "maintenance_operation_conflict", "maintenance_epoch_fenced", "maintenance_session_mismatch", "maintenance_busy", "maintenance_source_drift", "maintenance_quiescence_unproven", "maintenance_phase_conflict", "maintenance_recovery_required", "maintenance_artifact_conflict", "maintenance_input_conflict", "maintenance_checkpoint_conflict", "maintenance_prerequisite_unresolved", "maintenance_snapshot_required", "maintenance_exclusion_unavailable", "maintenance_writer_fenced"},
	"INTERNAL_ERROR":       {"maintenance_storage_unavailable", "maintenance_integrity_failure", "maintenance_checkpoint_missing"},
}

func DecodeMaintenanceErrorDetails(code string, raw json.RawMessage) (p MaintenanceErrorDetails, err error) {
	if e := maintenanceDecode(raw, &p, nil); e != nil {
		return p, e
	}
	if !slices.Contains(maintenanceRefusals[code], p.ErrorKind) || maintenanceFields(p.Method) == nil || (p.OperationID != "" && !maintenanceID(p.OperationID)) || (p.SessionID != "" && !maintenanceID(p.SessionID)) || p.ErrorKind == "maintenance_writer_fenced" && p.SessionID == "" {
		return p, Error("INVALID_PARAMS", "invalid maintenance refusal")
	}
	return p, nil
}
func MaintenanceError(code, kind, method, operation, session string) *transport.ProtocolError {
	d := MaintenanceErrorDetails{ErrorKind: kind, Method: method, OperationID: operation, SessionID: session}
	raw, e := json.Marshal(d)
	if e == nil {
		_, e = DecodeMaintenanceErrorDetails(code, raw)
	}
	if e != nil {
		return Error("INTERNAL_ERROR", "invalid maintenance refusal classification")
	}
	return &transport.ProtocolError{Code: code, Message: kind, Details: map[string]any{"error_kind": kind, "method": method, "operation_id": operation, "session_id": session}}
}

func DecodeMaintenanceBeginParams(raw json.RawMessage) (MaintenanceRequest, error) {
	return DecodeMaintenanceParams(MethodMaintenanceSessionBegin, raw)
}
func DecodeMaintenanceBeginResult(raw json.RawMessage) (MaintenanceResult, error) {
	return DecodeMaintenanceResult(MethodMaintenanceSessionBegin, raw)
}

func DecodeMaintenanceResumeParams(raw json.RawMessage) (MaintenanceRequest, error) {
	return DecodeMaintenanceParams(MethodMaintenanceSessionResume, raw)
}
func DecodeMaintenanceResumeResult(raw json.RawMessage) (MaintenanceResult, error) {
	return DecodeMaintenanceResult(MethodMaintenanceSessionResume, raw)
}

func DecodeMaintenanceStateParams(raw json.RawMessage) (MaintenanceRequest, error) {
	return DecodeMaintenanceParams(MethodMaintenanceSessionState, raw)
}
func DecodeMaintenanceStateResult(raw json.RawMessage) (MaintenanceResult, error) {
	return DecodeMaintenanceResult(MethodMaintenanceSessionState, raw)
}

func DecodeMaintenanceInventoryParams(raw json.RawMessage) (MaintenanceRequest, error) {
	return DecodeMaintenanceParams(MethodMaintenanceSourceInventory, raw)
}
func DecodeMaintenanceInventoryResult(raw json.RawMessage) (MaintenanceResult, error) {
	return DecodeMaintenanceResult(MethodMaintenanceSourceInventory, raw)
}

func DecodeMaintenanceSnapshotParams(raw json.RawMessage) (MaintenanceRequest, error) {
	return DecodeMaintenanceParams(MethodMaintenanceSnapshot, raw)
}
func DecodeMaintenanceSnapshotResult(raw json.RawMessage) (MaintenanceResult, error) {
	return DecodeMaintenanceResult(MethodMaintenanceSnapshot, raw)
}

func DecodeMaintenanceProgressParams(raw json.RawMessage) (MaintenanceRequest, error) {
	return DecodeMaintenanceParams(MethodMaintenanceProgress, raw)
}
func DecodeMaintenanceProgressResult(raw json.RawMessage) (MaintenanceResult, error) {
	return DecodeMaintenanceResult(MethodMaintenanceProgress, raw)
}

// DecodeMaintenanceCheckpoint validates a retained or independently forwarded
// checkpoint with the same complete presence and digest rules as the envelopes.
func DecodeMaintenanceCheckpoint(raw json.RawMessage) (p MaintenanceCheckpoint, err error) {
	err = maintenanceDecode(raw, &p, nil)
	return
}
