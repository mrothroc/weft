package maintenance

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

const SourceRowsFormat = "core-owned-rows-v1"
const SourceQueryFormat = "core-maintenance-query-v1"

var ErrSourcePayload = errors.New("invalid maintenance source payload")

// SourceRows is an owner-issued bounded page. Record schemas and provenance
// validation remain inside their native owners and receiving owners.
type SourceRows struct {
	Version       int      `json:"version"`
	SourceID      string   `json:"source_id"`
	SchemaDigest  string   `json:"schema_digest"`
	RecordFormats []string `json:"record_formats"`
	RecordIDs     []string `json:"record_ids"`
	Ordinals      []uint64 `json:"ordinals"`
	Records       [][]byte `json:"records"`
}

type SourceQuery struct {
	Version        int    `json:"version"`
	SourceID       string `json:"source_id"`
	Representation string `json:"representation"`
}

func validSourceID(id string) bool {
	return utf8.ValidString(id) && strings.TrimSpace(id) != "" && len(id) <= 512
}
func sourceObject(payload public.MaintenancePayload, format string, value any, keys []string) (map[string]json.RawMessage, error) {
	if payload.Format != format || payload.Data == nil || len(payload.Data) > 1<<20 || payload.Digest != public.MaintenanceBytesDigest(payload.Data) {
		return nil, ErrSourcePayload
	}
	if err := jsonstrict.Decode(payload.Data, value, jsonstrict.WithMaxBytes(1<<20), jsonstrict.WithMaxDepth(32)); err != nil {
		return nil, errors.Join(ErrSourcePayload, err)
	}
	object, err := jsonstrict.Object(payload.Data, keys)
	if err != nil || len(object) != len(keys) {
		return nil, ErrSourcePayload
	}
	for _, key := range keys {
		if raw, ok := object[key]; !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, ErrSourcePayload
		}
	}
	return object, nil
}
func DecodeSourceRows(payload public.MaintenancePayload) (rows SourceRows, err error) {
	object, err := sourceObject(payload, SourceRowsFormat, &rows, []string{"version", "source_id", "schema_digest", "record_formats", "record_ids", "ordinals", "records"})
	if err != nil {
		return rows, err
	}
	n := len(rows.RecordIDs)
	if rows.Version != 1 || !validSourceID(rows.SourceID) || !public.ValidLifecycleDigest(rows.SchemaDigest) || n > 64 || len(rows.RecordFormats) != n || len(rows.Ordinals) != n || len(rows.Records) != n {
		return rows, ErrSourcePayload
	}
	var encoded []string
	if err = json.Unmarshal(object["records"], &encoded); err != nil {
		return rows, ErrSourcePayload
	}
	seen := map[string]bool{}
	for i, id := range rows.RecordIDs {
		if !validSourceID(id) || seen[id] || !validSourceID(rows.RecordFormats[i]) || rows.Ordinals[i] > 1<<53-1 || i > 0 && rows.Ordinals[i] <= rows.Ordinals[i-1] || len(rows.Records[i]) == 0 || base64.StdEncoding.EncodeToString(rows.Records[i]) != encoded[i] {
			return rows, ErrSourcePayload
		}
		seen[id] = true
	}
	return rows, nil
}
func EncodeSourceRows(rows SourceRows) (public.MaintenancePayload, error) {
	if !validSourceID(rows.SourceID) {
		return public.MaintenancePayload{}, ErrSourcePayload
	}
	for _, id := range append(append([]string{}, rows.RecordIDs...), rows.RecordFormats...) {
		if !validSourceID(id) {
			return public.MaintenancePayload{}, ErrSourcePayload
		}
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	p := public.MaintenancePayload{Format: SourceRowsFormat, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	_, err = DecodeSourceRows(p)
	return p, err
}
func DecodeSourceQuery(payload public.MaintenancePayload) (q SourceQuery, err error) {
	if _, err = sourceObject(payload, SourceQueryFormat, &q, []string{"version", "source_id", "representation"}); err != nil {
		return q, err
	}
	if q.Version != 1 || !validSourceID(q.SourceID) || q.Representation != "rows" && q.Representation != "image" {
		return q, ErrSourcePayload
	}
	return q, nil
}
func EncodeSourceQuery(q SourceQuery) (public.MaintenancePayload, error) {
	if !validSourceID(q.SourceID) {
		return public.MaintenancePayload{}, ErrSourcePayload
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	p := public.MaintenancePayload{Format: SourceQueryFormat, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	_, err = DecodeSourceQuery(p)
	return p, err
}
