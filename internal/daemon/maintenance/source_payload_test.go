package maintenance

import (
	"encoding/json"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestSourceRowsClosedOpaquePayload(t *testing.T) {
	rows := SourceRows{Version: 1, SourceID: "source", SchemaDigest: strings.Repeat("a", 64), RecordFormats: []string{"owner-row-v1"}, RecordIDs: []string{"record"}, Ordinals: []uint64{0}, Records: [][]byte{[]byte(`{"original":"unchanged"}`)}}
	payload, err := EncodeSourceRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSourceRows(payload)
	if err != nil || string(decoded.Records[0]) != string(rows.Records[0]) {
		t.Fatal(decoded, err)
	}
	for _, arm := range []string{"unknown", "null", "mismatched-arrays", "repeated-ordinal", "digest", "oversized"} {
		t.Run(arm, func(t *testing.T) {
			candidate := payload
			switch arm {
			case "unknown":
				candidate.Data = []byte(strings.Replace(string(payload.Data), `"version":1`, `"version":1,"sql":"forbidden"`, 1))
			case "null":
				candidate.Data = []byte(strings.Replace(string(payload.Data), `"record_ids":["record"]`, `"record_ids":null`, 1))
			case "mismatched-arrays":
				candidate.Data = []byte(strings.Replace(string(payload.Data), `"record_ids":["record"]`, `"record_ids":[]`, 1))
			case "repeated-ordinal":
				duplicate := rows
				duplicate.RecordFormats = []string{"owner-row-v1", "owner-row-v1"}
				duplicate.RecordIDs = []string{"one", "two"}
				duplicate.Ordinals = []uint64{0, 0}
				duplicate.Records = [][]byte{[]byte(`{}`), []byte(`{}`)}
				candidate.Data, _ = json.Marshal(duplicate)
			case "digest":
				candidate.Digest = strings.Repeat("f", 64)
			case "oversized":
				candidate.Data = make([]byte, (1<<20)+1)
			}
			if arm != "digest" {
				candidate.Digest = public.MaintenanceBytesDigest(candidate.Data)
			}
			if _, err := DecodeSourceRows(candidate); err == nil {
				t.Fatal("invalid source capsule accepted", arm)
			}
		})
	}
}

func TestSourceQueryClosedPayload(t *testing.T) {
	for _, kind := range []string{"rows", "image"} {
		payload, err := EncodeSourceQuery(SourceQuery{Version: 1, SourceID: "source", Representation: kind})
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{
			strings.Replace(string(payload.Data), `"version":1`, `"version":1,"table":"forbidden"`, 1),
			strings.Replace(string(payload.Data), `"source_id":"source"`, `"source_id":null`, 1),
			strings.Replace(string(payload.Data), `"representation":"`+kind+`"`, `"representation":"sql"`, 1),
		} {
			payload.Data = []byte(raw)
			payload.Digest = public.MaintenanceBytesDigest(payload.Data)
			if _, err := DecodeSourceQuery(payload); err == nil {
				t.Fatal("foreign private query accepted")
			}
		}
	}
	if _, err := EncodeSourceQuery(SourceQuery{Version: 1, SourceID: string([]byte{0xff}), Representation: "rows"}); err == nil {
		t.Error("source query encoder normalized an invalid identity")
	}
	rows := SourceRows{Version: 1, SourceID: string([]byte{0xff}), SchemaDigest: strings.Repeat("a", 64), RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	if _, err := EncodeSourceRows(rows); err == nil {
		t.Fatal("source row encoder normalized an invalid identity")
	}
}
