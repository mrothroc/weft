package sqliteguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type chunkPort interface {
	ReadChunk(context.Context, public.MaintenanceArtifact, uint64, uint64) (public.MaintenanceArtifact, error)
}

func TestM0ArtifactChunkValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot")
	data := []byte("retained immutable image")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	digest, identity, err := artifactEvidence(path)
	if err != nil {
		t.Fatal(err)
	}
	a := SnapshotArtifact{Path: path, Fingerprint: public.MaintenanceBytesDigest([]byte("logical")), Digest: digest, Identity: identity}
	port, ok := any(a).(chunkPort)
	if !ok {
		t.Fatal("bounded retained chunk reader missing")
	}
	header := public.MaintenanceArtifact{ArtifactID: "artifact", SourceID: "source", SourceIdentity: "source-file", Format: "sqlite-image-v1", SchemaDigest: digest, LogicalDigest: a.Fingerprint, ContentDigest: digest, SizeBytes: uint64(len(data))}
	var got []byte
	var chunks []public.MaintenanceArtifact
	for offset := uint64(0); offset < uint64(len(data)); {
		chunk, e := port.ReadChunk(t.Context(), header, offset, 5)
		if e != nil {
			t.Fatal(e)
		}
		if chunk.Offset != offset || chunk.Complete != (offset+uint64(len(chunk.Data)) == header.SizeBytes) {
			t.Fatal("unverified artifact chunk accepted")
		}
		got = append(got, chunk.Data...)
		chunks = append(chunks, chunk)
		offset += uint64(len(chunk.Data))
	}
	if string(got) != string(data) {
		t.Fatal("chunk assembly changed retained bytes")
	}
	verifier, ok := any(a).(interface {
		VerifyChunks(public.MaintenanceArtifact, []public.MaintenanceArtifact) error
	})
	if !ok {
		t.Fatal("artifact sequence verifier missing")
	}
	if err = verifier.VerifyChunks(header, chunks); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"gap", "order", "truncated", "corrupt", "foreign"} {
		t.Run("sequence-"+kind, func(t *testing.T) {
			bad := append([]public.MaintenanceArtifact{}, chunks...)
			switch kind {
			case "gap":
				bad[1].Offset++
			case "order":
				bad[0], bad[1] = bad[1], bad[0]
			case "truncated":
				bad = bad[:len(bad)-1]
			case "corrupt":
				bad[0].Data = append([]byte{}, bad[0].Data...)
				bad[0].Data[0] ^= 1
			case "foreign":
				bad[1].SourceID = "other"
			}
			if verifier.VerifyChunks(header, bad) == nil {
				t.Fatal("unverified artifact chunk accepted", kind)
			}
		})
	}
	for _, kind := range []string{"digest", "logical", "size", "range", "limit", "changed", "identity", "alias", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			h := header
			offset, limit := uint64(0), uint64(5)
			ctx := t.Context()
			switch kind {
			case "digest":
				h.ContentDigest = public.MaintenanceBytesDigest([]byte("other"))
			case "logical":
				h.LogicalDigest = h.ContentDigest
			case "size":
				h.SizeBytes++
			case "range":
				offset = h.SizeBytes + 1
			case "limit":
				limit = 1<<20 + 1
			case "changed":
				if e := os.WriteFile(path, []byte("corrupt"), 0600); e != nil {
					t.Fatal(e)
				}
				defer func() { _ = os.WriteFile(path, data, 0600) }()
			case "identity":
				if e := os.Rename(path, path+".old"); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(path, data, 0600); e != nil {
					t.Fatal(e)
				}
				defer func() { _ = os.Remove(path); _ = os.Rename(path+".old", path) }()
			case "alias":
				if e := os.Rename(path, path+".old"); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink(path+".old", path); e != nil {
					t.Fatal(e)
				}
				defer func() { _ = os.Remove(path); _ = os.Rename(path+".old", path) }()
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if _, e := port.ReadChunk(ctx, h, offset, limit); e == nil {
				t.Fatal("unverified artifact chunk accepted", kind)
			}
		})
	}
}

func TestMaintenanceStagingInputValidation(t *testing.T) {
	_, _, request := maintenanceSessionFixture(t)
	request.Session.Epoch = "1"
	digest := public.MaintenanceBytesDigest([]byte("dataset"))
	checkpoint := public.MaintenanceCheckpoint{Target: request.Session.Target, Plan: request.Session.Plan, SourceID: "source", SourceIdentity: "source", Sequence: 0, SourceDigest: digest, ExportDigest: digest, SchemaDigest: digest, CauseReceiptID: "begin-receipt"}
	var err error
	checkpoint.Digest, err = public.MaintenanceCheckpointDigest(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	payload := public.MaintenancePayload{Format: "opaque-native-rows", Data: []byte("owner bytes"), Digest: public.MaintenanceBytesDigest([]byte("owner bytes"))}
	input := public.MaintenanceExport{Issuer: request.Session.Target, PlanID: request.Session.Plan.PlanID, ManifestDigest: request.Session.Plan.ManifestDigest, SourceID: "source", SourceIdentity: "source", SnapshotID: "snapshot", Kind: "records", DatasetDigest: digest, RecordCount: 1, TotalRecords: 1, Complete: true, Checkpoint: checkpoint, Payload: payload}
	request.Inputs = []public.MaintenanceExport{input}
	sources := []public.MaintenanceSource{{SourceID: "source", Identity: "source", OwnerID: request.Session.Target.OwnerID, StoreID: request.Session.Target.StoreID, Root: request.Session.Target.Root}}
	if err = validateStagingSources(sources, request); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"issuer", "source", "plan", "payload", "checkpoint", "gap", "duplicate", "dataset", "total", "snapshot-duplicate"} {
		t.Run(kind, func(t *testing.T) {
			p := request
			p.Inputs = append([]public.MaintenanceExport{}, request.Inputs...)
			switch kind {
			case "issuer":
				p.Inputs[0].Issuer.OwnerID = "foreign"
			case "source":
				p.Inputs[0].SourceIdentity = "foreign"
			case "plan":
				p.Inputs[0].ManifestDigest = digest
			case "payload":
				p.Inputs[0].Payload.Digest = digest
			case "checkpoint":
				p.Inputs[0].Checkpoint.Digest = digest
			case "gap":
				p.Inputs[0].FirstOrdinal = 1
			case "duplicate":
				p.Inputs = append(p.Inputs, p.Inputs[0])
			case "snapshot-duplicate":
				p.Inputs[0].Kind = "snapshot"
				p.Inputs[0].ArtifactID = "image"
				p.Inputs[0].ArtifactDigest = digest
				p.Inputs[0].RecordCount = 0
				p.Inputs[0].TotalRecords = 0
				p.Inputs = append(p.Inputs, p.Inputs[0])
			case "total":
				p.Inputs[0].TotalRecords = 2
				p.Inputs[0].Complete = false
				next := p.Inputs[0]
				next.FirstOrdinal = 1
				next.TotalRecords = 3
				next.RecordCount = 2
				next.Complete = true
				p.Inputs = append(p.Inputs, next)
			case "dataset":
				p.Inputs[0].TotalRecords = 2
				p.Inputs[0].Complete = false
				next := p.Inputs[0]
				next.FirstOrdinal = 1
				next.Complete = true
				next.DatasetDigest = public.MaintenanceBytesDigest([]byte("different"))
				p.Inputs = append(p.Inputs, next)
			}
			if err = validateStagingSources(sources, p); err == nil {
				t.Fatal("unverified staged input accepted", kind)
			}
		})
	}
}

func TestM0ArtifactReaderRequiresCompleteProfile(t *testing.T) {
	owner := NewOwner(nil, Config{})
	request := public.MaintenanceRequest{Version: 1, ArtifactID: "image", MaxBytes: 1}
	_, err := owner.ReadRetainedArtifact(t.Context(), request)
	requireUnsupportedPreflight(t, err)
	_, err = owner.ReadInventory(t.Context(), request)
	requireUnsupportedPreflight(t, err)
}
