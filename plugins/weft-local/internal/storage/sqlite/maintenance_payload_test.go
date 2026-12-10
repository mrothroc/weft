package sqlite

import (
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func localPlanFixture() public.MaintenancePayload {
	raw := []byte(`{"version":1,"purpose":"ownership-transfer","migration_id":"plan","mappings":[{"source_identity":"source","source_root":"/project","destination_namespace":"namespace","destination_root":"/project","aliases":[],"missing_reference_policy":"preserve-orphans"}],"source_fingerprint":"","mapping_digest":""}`)
	return public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
}
func TestMaintenanceOwnerPlanClosedPayload(t *testing.T) {
	original := localPlanFixture()
	if _, e := decodeLocalMaintenancePlan(original, false); e != nil {
		t.Fatal("valid initial mapping intent", e)
	}
	for _, arm := range []string{"format", "digest", "unknown", "missing", "null", "case", "duplicate", "policy", "relative-root", "duplicate-source", "unprepared"} {
		t.Run(arm, func(t *testing.T) {
			p := original
			p.Data = append([]byte{}, p.Data...)
			raw := string(p.Data)
			ready := false
			switch arm {
			case "format":
				p.Format = "unknown"
			case "digest":
				p.Digest = strings.Repeat("f", 64)
			case "unknown":
				raw = strings.Replace(raw, `"version":1`, `"extra":true,"version":1`, 1)
			case "missing":
				raw = strings.Replace(raw, `"aliases":[],`, "", 1)
			case "null":
				raw = strings.Replace(raw, `"aliases":[]`, `"aliases":null`, 1)
			case "case":
				raw = strings.Replace(raw, `"purpose"`, `"Purpose"`, 1)
			case "duplicate":
				raw = strings.Replace(raw, `"version":1`, `"version":1,"version":1`, 1)
			case "policy":
				raw = strings.Replace(raw, "preserve-orphans", "invent-entities", 1)
			case "relative-root":
				raw = strings.Replace(raw, `"source_root":"/project"`, `"source_root":"relative"`, 1)
			case "duplicate-source":
				raw = strings.Replace(raw, `"mappings":[`, `"mappings":[{"source_identity":"source","source_root":"/other","destination_namespace":"namespace","destination_root":"/project","aliases":[],"missing_reference_policy":"reject"},`, 1)
			case "unprepared":
				ready = true
			}
			if arm != "digest" {
				p.Data = []byte(raw)
				p.Digest = public.MaintenanceBytesDigest(p.Data)
			}
			if _, e := decodeLocalMaintenancePlan(p, ready); e == nil {
				t.Fatal("malformed owner mapping accepted")
			}
		})
	}
}

func TestMaintenanceOwnerQueryClosedPayload(t *testing.T) {
	for _, method := range []string{public.MethodMaintenanceSourceInventory, public.MethodMaintenanceSnapshot} {
		query, selection := "source-rows", "legacy-intents"
		if method == public.MethodMaintenanceSnapshot {
			query, selection = "backup-image", "complete-store"
		}
		raw := []byte(`{"version":1,"query":"` + query + `","source_identity":"source","selection":"` + selection + `"}`)
		p := public.MaintenancePayload{Format: "local-maintenance-query-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
		if _, e := decodeLocalMaintenanceQuery(p, method); e != nil {
			t.Fatal("source-issued query refused", method, e)
		}
		wrong := public.MethodMaintenanceSnapshot
		if method == wrong {
			wrong = public.MethodMaintenanceSourceInventory
		}
		if _, e := decodeLocalMaintenanceQuery(p, wrong); e == nil {
			t.Fatal("private query crossed its method profile")
		}
		p.Data = []byte(strings.Replace(string(raw), `"selection"`, `"table"`, 1))
		p.Digest = public.MaintenanceBytesDigest(p.Data)
		if _, e := decodeLocalMaintenanceQuery(p, method); e == nil {
			t.Fatal("caller table selector accepted")
		}
	}
}
