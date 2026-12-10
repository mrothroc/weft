package conformancetest

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Captured from the original Go scheduler encoders before the declaration move.
//
//go:embed testdata/scheduler_vectors.json
var schedulerVectors []byte

// RunSchedulerWire pins existing scheduler bytes and token-free command digests.
func RunSchedulerWire(t *testing.T) {
	t.Helper()
	var vectors []struct {
		Name, Kind string
		JSON       json.RawMessage
		Digest     string
	}
	if err := json.Unmarshal(schedulerVectors, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("missing scheduler vectors")
	}
	t.Run("scheduler-wire", func(t *testing.T) {
		for _, v := range vectors {
			t.Run(v.Name, func(t *testing.T) {
				var value any
				switch v.Kind {
				case "item":
					value = &daemonproto.WorkItem{}
				case "window":
					value = &daemonproto.FrontierWindow{}
				case "request":
					value = &daemonproto.SchedulerLeaseParams{}
				case "lease":
					value = &daemonproto.SchedulerWorkLease{}
				case "digest":
					var p struct {
						Acquisition daemonproto.SchedulerAcquisition
						Command     daemonproto.SchedulerLifecycleCommand
					}
					if err := json.Unmarshal(v.JSON, &p); err != nil {
						t.Fatal(err)
					}
					got, err := daemonproto.SchedulerLifecycleCommandDigest(p.Acquisition, p.Command)
					if err != nil || got != v.Digest {
						t.Fatalf("scheduler digest profile changed: %v", err)
					}
					p.Acquisition.Lease.Token = "different bearer"
					got, err = daemonproto.SchedulerLifecycleCommandDigest(p.Acquisition, p.Command)
					if err != nil || got != v.Digest {
						t.Fatal("digest includes bearer")
					}
					return
				default:
					t.Fatal("unknown scheduler vector kind")
				}
				if err := json.Unmarshal(v.JSON, value); err != nil {
					t.Fatal(err)
				}
				got, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				var compact bytes.Buffer
				if err = json.Compact(&compact, v.JSON); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, compact.Bytes()) {
					t.Fatalf("scheduler wire bytes changed: %s", v.Name)
				}
			})
		}
	})
}
