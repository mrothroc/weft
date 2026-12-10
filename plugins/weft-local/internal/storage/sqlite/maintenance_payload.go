package sqlite

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

var errMaintenancePayload = errors.New("invalid owner maintenance payload")

type localMaintenancePlan struct {
	Version           int                       `json:"version"`
	Purpose           string                    `json:"purpose"`
	MigrationID       string                    `json:"migration_id"`
	Mappings          []localMaintenanceMapping `json:"mappings"`
	SourceFingerprint string                    `json:"source_fingerprint"`
	MappingDigest     string                    `json:"mapping_digest"`
}
type localMaintenanceMapping struct {
	SourceIdentity         string   `json:"source_identity"`
	SourceRoot             string   `json:"source_root"`
	DestinationNamespace   string   `json:"destination_namespace"`
	DestinationRoot        string   `json:"destination_root"`
	Aliases                []string `json:"aliases"`
	MissingReferencePolicy string   `json:"missing_reference_policy"`
}

func localMaintenanceID(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= 512
}
func localMaintenanceRoot(s string) bool {
	return len(s) <= 4096 && filepath.IsAbs(s) && filepath.Clean(s) == s
}
func localMaintenanceDigest(s string) bool { return public.ValidLifecycleDigest(s) }

// Each private profile is a closed typed object. Presence checks add required
// and non-null members to jsonstrict's recursive unknown/duplicate/case checks.
// Nullable historical columns have their own explicit row decoder.
func decodeLocalMaintenanceObject(raw []byte, out any) error {
	if e := jsonstrict.Decode(raw, out, jsonstrict.WithMaxDepth(32), jsonstrict.WithMaxBytes(1<<20)); e != nil {
		return errors.Join(errMaintenancePayload, e)
	}
	t := reflect.TypeOf(out)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct {
		return errMaintenancePayload
	}
	keys := jsonstrict.KeysOf(t.Elem())
	object, e := jsonstrict.Object(raw, keys)
	if e != nil {
		return errors.Join(errMaintenancePayload, e)
	}
	if len(object) != len(keys) {
		return errMaintenancePayload
	}
	for _, key := range keys {
		value, ok := object[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errMaintenancePayload
		}
	}
	return nil
}
func localMaintenancePayloadBytes(p public.MaintenancePayload, format string) ([]byte, error) {
	if p.Format != format || p.Data == nil || len(p.Data) > 1<<20 || p.Digest != public.MaintenanceBytesDigest(p.Data) {
		return nil, errMaintenancePayload
	}
	return p.Data, nil
}
func decodeLocalMaintenancePlan(payload public.MaintenancePayload, prepared bool) (plan localMaintenancePlan, err error) {
	raw, err := localMaintenancePayloadBytes(payload, "local-maintenance-plan-v1")
	if err != nil {
		return plan, err
	}
	if err = decodeLocalMaintenanceObject(raw, &plan); err != nil {
		return plan, err
	}
	if (plan.Version != 1 && plan.Version != 2) || plan.Purpose != "ownership-transfer" || !localMaintenanceID(plan.MigrationID) || len(plan.Mappings) == 0 {
		return plan, errMaintenancePayload
	}
	object, err := jsonstrict.Object(raw, []string{"mappings"})
	if err != nil {
		return plan, err
	}
	var mappings []json.RawMessage
	if err = json.Unmarshal(object["mappings"], &mappings); err != nil {
		return plan, err
	}
	seen := map[string]bool{}
	native := make([]sqliteguard.Mapping, 0, len(mappings))
	for i, rawMapping := range mappings {
		if err = decodeLocalMaintenanceObject(rawMapping, &plan.Mappings[i]); err != nil {
			return plan, err
		}
		m := plan.Mappings[i]
		if !localMaintenanceID(m.SourceIdentity) || !localMaintenanceRoot(m.SourceRoot) || !localMaintenanceID(m.DestinationNamespace) || !localMaintenanceRoot(m.DestinationRoot) || seen[m.SourceIdentity] || m.MissingReferencePolicy != "preserve-orphans" && m.MissingReferencePolicy != "reject" {
			return plan, errMaintenancePayload
		}
		seen[m.SourceIdentity] = true
		aliases := map[string]bool{}
		for _, a := range m.Aliases {
			if !localMaintenanceID(a) || aliases[a] {
				return plan, errMaintenancePayload
			}
			aliases[a] = true
		}
		native = append(native, sqliteguard.Mapping{SourceIdentity: m.SourceIdentity, SourceRoot: m.SourceRoot, ProviderNamespace: m.DestinationNamespace, RepoRoot: m.DestinationRoot})
	}
	digest, err := sqliteguard.MappingDigest(native)
	if err != nil {
		return plan, err
	}
	if plan.MappingDigest != "" && plan.MappingDigest != digest {
		return plan, errMaintenancePayload
	}
	if plan.SourceFingerprint != "" && !localMaintenanceDigest(plan.SourceFingerprint) {
		return plan, errMaintenancePayload
	}
	if prepared && (!localMaintenanceDigest(plan.SourceFingerprint) || plan.MappingDigest != digest) {
		return plan, errMaintenancePayload
	}
	return plan, nil
}

type localMaintenanceQuery struct {
	Version        int    `json:"version"`
	Query          string `json:"query"`
	SourceIdentity string `json:"source_identity"`
	Selection      string `json:"selection"`
}

func decodeLocalMaintenanceQuery(payload public.MaintenancePayload, method string) (query localMaintenanceQuery, err error) {
	raw, err := localMaintenancePayloadBytes(payload, "local-maintenance-query-v1")
	if err != nil {
		return query, err
	}
	if err = decodeLocalMaintenanceObject(raw, &query); err != nil {
		return query, err
	}
	if query.Version != 1 || !localMaintenanceID(query.SourceIdentity) {
		return query, errMaintenancePayload
	}
	switch method {
	case public.MethodMaintenanceSourceInventory:
		if query.Query != "source-rows" || (query.Selection != "legacy-intents" && query.Selection != "session-proof") {
			return query, errMaintenancePayload
		}
	case public.MethodMaintenanceSnapshot:
		if query.Query != "backup-image" || query.Selection != "complete-store" {
			return query, errMaintenancePayload
		}
	default:
		return query, errMaintenancePayload
	}
	return query, nil
}

// The following seven records complete the approved ten local envelope types;
// the two neutral source-owner envelopes remain in maintenance/source_payload.go.
type localMaintenanceRecord struct {
	Version        int    `json:"version"`
	Kind           string `json:"kind"`
	SourceIdentity string `json:"source_identity"`
	SourceID       string `json:"source_id"`
	Ordinal        uint64 `json:"ordinal"`
	OriginalFormat string `json:"original_format"`
	OriginalBytes  []byte `json:"original_bytes"`
	OriginalDigest string `json:"original_digest"`
}
type localMaintenanceHistoryRow struct {
	ID             string  `json:"id"`
	TaskID         string  `json:"task_id"`
	Question       string  `json:"question"`
	OptionsJSON    string  `json:"options_json"`
	MetadataJSON   string  `json:"metadata_json"`
	CreatedAt      string  `json:"created_at"`
	ResolvedAt     *string `json:"resolved_at"`
	Answer         string  `json:"answer"`
	ResolvedBy     string  `json:"resolved_by"`
	ExecutorName   string  `json:"executor_name"`
	ContextSummary string  `json:"context_summary"`
	WorktreePath   string  `json:"worktree_path"`
}
type localMaintenanceIntentRow struct {
	PauseID        string  `json:"pause_id"`
	TaskID         string  `json:"task_id"`
	ProjectRoot    string  `json:"project_root"`
	PayloadVersion int     `json:"payload_version"`
	EventJSON      string  `json:"event_json"`
	CreatedAt      string  `json:"created_at"`
	ConsumedAt     *string `json:"consumed_at"`
}
type localMaintenanceBatch struct {
	Version        int                      `json:"version"`
	SourceIdentity string                   `json:"source_identity"`
	SnapshotID     string                   `json:"snapshot_id"`
	BatchID        string                   `json:"batch_id"`
	Ordinal        uint64                   `json:"ordinal"`
	Records        []localMaintenanceRecord `json:"records"`
	SourceDigest   string                   `json:"source_digest"`
}
type localMaintenanceStep struct {
	Version        int    `json:"version"`
	Step           string `json:"step"`
	CommandFormat  string `json:"command_format"`
	CommandBytes   []byte `json:"command_bytes"`
	CommandDigest  string `json:"command_digest"`
	SourceIdentity string `json:"source_identity"`
	SourceDigest   string `json:"source_digest"`
}
type localMaintenanceEvidence struct {
	Version               int               `json:"version"`
	ManifestDigest        string            `json:"manifest_digest"`
	SourceDigest          string            `json:"source_digest"`
	DestinationDigest     string            `json:"destination_digest"`
	Counts                map[string]uint64 `json:"counts"`
	FrozenAdmissionDigest string            `json:"frozen_admission_digest"`
	ConsumerMatrixDigest  string            `json:"consumer_matrix_digest"`
	DrainEvidenceDigest   string            `json:"drain_evidence_digest"`
	Ready                 bool              `json:"ready"`
}
type localMaintenanceResult struct {
	Version        int    `json:"version"`
	ResultFormat   string `json:"result_format"`
	OriginalResult []byte `json:"original_result"`
	ResultDigest   string `json:"result_digest"`
}

// ValidateM0Payload is a data decoder, never a dispatcher or an effect permit.
// The explicit complete owner still has to verify original sources/receipts.
func (plan localMaintenancePlan) ValidateM0Payload(payload public.MaintenancePayload) error {
	if plan.Version != 2 {
		return errMaintenancePayload
	}
	raw, err := localMaintenancePayloadBytes(payload, payload.Format)
	if err != nil {
		return err
	}
	switch payload.Format {
	case "local-maintenance-step-v1":
		var step localMaintenanceStep
		if err = decodeLocalMaintenanceObject(raw, &step); err != nil {
			return err
		}
		if step.Version != 1 || step.Step != "checkpoint" || step.CommandFormat != "evidence-v1" || !plan.maintenanceSource(step.SourceIdentity) || !localMaintenanceDigest(step.SourceDigest) || step.CommandDigest != public.MaintenanceBytesDigest(step.CommandBytes) || !localBinaryCanonical(raw, "command_bytes", step.CommandBytes) {
			return errMaintenancePayload
		}
		return decodeM0Evidence(step.CommandBytes)
	case "local-maintenance-result-v1":
		var result localMaintenanceResult
		if err = decodeLocalMaintenanceObject(raw, &result); err != nil {
			return err
		}
		if result.Version != 1 || result.ResultDigest != public.MaintenanceBytesDigest(result.OriginalResult) || !localBinaryCanonical(raw, "original_result", result.OriginalResult) {
			return errMaintenancePayload
		}
		switch result.ResultFormat {
		case "evidence-v1":
			return decodeM0Evidence(result.OriginalResult)
		case "source-batch-v1":
			return plan.decodeM0Batch(result.OriginalResult)
		default:
			return errMaintenancePayload
		}
	default:
		return errMaintenancePayload
	}
}
func (plan localMaintenancePlan) maintenanceSource(identity string) bool {
	for _, mapping := range plan.Mappings {
		if mapping.SourceIdentity == identity {
			return true
		}
	}
	return false
}
func localBinaryCanonical(raw []byte, key string, value []byte) bool {
	object, err := jsonstrict.Object(raw, []string{key})
	if err != nil {
		return false
	}
	var encoded string
	return json.Unmarshal(object[key], &encoded) == nil && len(value) > 0 && base64.StdEncoding.EncodeToString(value) == encoded
}
func decodeM0Evidence(raw []byte) error {
	var value localMaintenanceEvidence
	if err := decodeLocalMaintenanceObject(raw, &value); err != nil {
		return err
	}
	if value.Version != 1 || !localMaintenanceDigest(value.ManifestDigest) || len(value.Counts) != 4 {
		return errMaintenancePayload
	}
	for _, key := range []string{"history", "intents", "reconciled", "unresolved"} {
		n, ok := value.Counts[key]
		if !ok || n > 1<<53-1 {
			return errMaintenancePayload
		}
	}
	for _, digest := range []string{value.SourceDigest, value.DestinationDigest, value.FrozenAdmissionDigest, value.ConsumerMatrixDigest, value.DrainEvidenceDigest} {
		if digest != "" && !localMaintenanceDigest(digest) || value.Ready && digest == "" {
			return errMaintenancePayload
		}
	}
	if value.Ready && value.Counts["unresolved"] != 0 {
		return errMaintenancePayload
	}
	return nil
}
func (plan localMaintenancePlan) decodeM0Batch(raw []byte) error {
	var batch localMaintenanceBatch
	if err := decodeLocalMaintenanceObject(raw, &batch); err != nil {
		return err
	}
	if !plan.maintenanceSource(batch.SourceIdentity) {
		return errMaintenancePayload
	}
	return decodeM0BatchForSource(raw, batch.SourceIdentity)
}
func decodeM0BatchForSource(raw []byte, identity string) error {
	var batch localMaintenanceBatch
	if err := decodeLocalMaintenanceObject(raw, &batch); err != nil {
		return err
	}
	if batch.Version != 1 || batch.SourceIdentity != identity || !localMaintenanceID(batch.SnapshotID) || !localMaintenanceID(batch.BatchID) || batch.Ordinal > 1<<53-1 || !localMaintenanceDigest(batch.SourceDigest) || len(batch.Records) > 64 {
		return errMaintenancePayload
	}
	object, err := jsonstrict.Object(raw, []string{"records"})
	if err != nil {
		return err
	}
	var records []json.RawMessage
	if err = json.Unmarshal(object["records"], &records); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, record := range batch.Records {
		if err = decodeLocalMaintenanceObject(records[i], &record); err != nil {
			return err
		}
		if record.Version != 1 || record.SourceIdentity != batch.SourceIdentity || !localMaintenanceID(record.SourceID) || seen[record.SourceID] || record.Ordinal > 1<<53-1 || i > 0 && record.Ordinal <= batch.Records[i-1].Ordinal || record.OriginalDigest != public.MaintenanceBytesDigest(record.OriginalBytes) || !localBinaryCanonical(records[i], "original_bytes", record.OriginalBytes) {
			return errMaintenancePayload
		}
		seen[record.SourceID] = true
		switch record.Kind {
		case "history":
			if record.OriginalFormat != "core-history-v0" {
				return errMaintenancePayload
			}
			var row localMaintenanceHistoryRow
			if err = decodeLocalMaintenanceNullable(record.OriginalBytes, &row, "resolved_at"); err != nil {
				return err
			}
			if !localMaintenanceID(row.ID) || !json.Valid([]byte(row.OptionsJSON)) || !json.Valid([]byte(row.MetadataJSON)) || !localOriginalTime(row.CreatedAt) || row.ResolvedAt != nil && !localOriginalTime(*row.ResolvedAt) {
				return errMaintenancePayload
			}
		case "intent":
			if record.OriginalFormat != "local-intent-v1" {
				return errMaintenancePayload
			}
			var row localMaintenanceIntentRow
			if err = decodeLocalMaintenanceNullable(record.OriginalBytes, &row, "consumed_at"); err != nil {
				return err
			}
			if !localMaintenanceID(row.PauseID) || !localMaintenanceRoot(row.ProjectRoot) || row.PayloadVersion != 1 || !json.Valid([]byte(row.EventJSON)) || !localOriginalTime(row.CreatedAt) || row.ConsumedAt != nil && !localOriginalTime(*row.ConsumedAt) {
				return errMaintenancePayload
			}
		default:
			return errMaintenancePayload
		}
	}
	return nil
}
func localOriginalTime(value string) bool {
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}
func decodeLocalMaintenanceNullable(raw []byte, value any, nullable string) error {
	if err := jsonstrict.Decode(raw, value, jsonstrict.WithMaxBytes(1<<20), jsonstrict.WithMaxDepth(32)); err != nil {
		return errors.Join(errMaintenancePayload, err)
	}
	keys := jsonstrict.KeysOf(reflect.TypeOf(value).Elem())
	object, err := jsonstrict.Object(raw, keys)
	if err != nil || len(object) != len(keys) {
		return errMaintenancePayload
	}
	for _, key := range keys {
		b, ok := object[key]
		if !ok || key != nullable && bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
			return errMaintenancePayload
		}
	}
	return nil
}
