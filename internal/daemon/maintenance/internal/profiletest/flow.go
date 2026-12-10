package profiletest

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
)

func OwnerFlow(t *testing.T, mixed bool, modes ...string) {
	NativeModes(t, func(t *testing.T, fullHost bool) {
		NoDescendantsCleanup(t)
		fixtures := []*ownerProfileFixture{}
		begins := []public.MaintenanceRequest{}
		sources := []public.MaintenanceSource{}
		targets := []public.MaintenanceTarget{}
		for i := 0; i < 3; i++ {
			f := NewOwnerProfileFixture(t, fullHost)
			fixtures = append(fixtures, f)
			f.NP = profilePrepare(t, profileNativePort{f.Native.Owner}, f.NP)
			if err := WithOwnerProfileProvider(t, f, func(port ProfilePort) error { f.PP = profilePrepare(t, port, f.PP); return nil }); err != nil {
				t.Fatal(err)
			}
			sources = append(sources, f.NP.Sources...)
			sources = append(sources, f.PP.Sources...)
			targets = append(targets, f.NP.Session.Target, f.PP.Session.Target)
		}
		manifest, err := public.MaintenanceManifestDigest("owner-profiles", sources, targets)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fixtures {
			for _, p := range []*public.MaintenanceRequest{&f.NP, &f.PP} {
				p.Sources = append([]public.MaintenanceSource{}, sources...)
				p.Targets = append([]public.MaintenanceTarget{}, targets...)
				p.Session.Plan.ManifestDigest = manifest
				p.Prepare = false
				p.Limit = 0
				p.OperationID = "begin"
				begins = append(begins, *p)
			}
		}
		if err = maintenance.CheckM0BeginRegistries(begins); err != nil {
			t.Fatal("before-first-Begin registry", err)
		}
		nativeResults := []public.MaintenanceResult{}
		for _, f := range fixtures {
			nativeResults = append(nativeResults, profileBeginNative(t, f, f.NP))
		}
		// Provider processes start only after every core has fenced; this is fixture
		// setup, not the parent's whole-plan atomic-prerequisite implementation.
		ports := []ProfilePort{}
		results := []public.MaintenanceResult{}
		var run func(int) error
		run = func(index int) error {
			if index < len(fixtures) {
				f := fixtures[index]
				return WithOwnerProfileProvider(t, f, func(port ProfilePort) error {
					result, e := port.Call(t.Context(), public.MethodMaintenanceSessionBegin, f.PP)
					if e != nil {
						return e
					}
					ports = append(ports, port)
					results = append(results, result)
					return run(index + 1)
				})
			}
			registry, e := maintenance.BuildM0OwnerRegistry(sources, targets)
			if e != nil {
				return e
			}
			byKey := map[maintenance.M0OwnerKey][]public.MaintenanceExport{}
			allPorts := map[maintenance.M0OwnerKey]ProfilePort{}
			allResults := map[maintenance.M0OwnerKey]public.MaintenanceResult{}
			for i, f := range fixtures {
				nport := profileNativePort{f.Native.Owner}
				nkey := maintenance.M0OwnerKey{OwnerID: "native-history", AttachmentIdentity: f.Native.Identity}

				allPorts[nkey] = nport
				allResults[nkey] = nativeResults[i]
				id, e := sqliteguard.FileIdentity(f.Selected.DBPath)
				if e != nil {
					return e
				}
				key := maintenance.M0OwnerKey{OwnerID: "provider", AttachmentIdentity: id}

				allPorts[key] = ports[i]
				allResults[key] = results[i]
			}
			for i, owner := range registry.Owners() {
				port := allPorts[owner.Key]
				result := allResults[owner.Key]
				epochs := []int{2, 1, 3, 1, 2, 1}
				wanted := 1
				if mixed {
					wanted = epochs[i]
				}
				previous := []public.MaintenanceExport{}
				if wanted > 1 {
					previous = profileExports(t, port, result, "image-before-resume", sources)
				}
				for epoch := 1; epoch < wanted; epoch++ {
					request := public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: fmt.Sprintf("resume-%d-%d", i, epoch), Payload: result.Payload}
					resumed, e := port.Call(t.Context(), public.MethodMaintenanceSessionResume, request)
					if e != nil {
						return e
					}
					if resumed.Session.Epoch != strconv.Itoa(epoch+1) {
						t.Fatal("issuer epoch did not advance independently")
					}
					result = resumed
				}
				allResults[owner.Key] = result
				byKey[owner.Key] = profileExports(t, port, result, "image-"+result.Session.Epoch, sources)
				if wanted > 1 {
					profileAssertRetainedViews(t, port, result.Session, previous)
				}
			}
			all := []public.MaintenanceExport{}
			for _, owner := range registry.Owners() {
				all = append(all, byKey[owner.Key]...)
			}
			for _, owner := range registry.Owners() {
				result := allResults[owner.Key]
				port := allPorts[owner.Key]
				request := public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: "prepare-evidence", Mode: "prepare", Inputs: all, Commands: []public.MaintenanceCommand{}}
				prepared, e := port.Call(t.Context(), public.MethodMaintenanceProgress, request)
				if e != nil {
					return fmt.Errorf("six-owner complete staging rejected: %w", e)
				}
				if len(prepared.Commands) != 1 || len(prepared.RequiredSources) != 12 {
					t.Fatal("six-owner command incomplete")
				}
				if len(modes) > 0 && modes[0] == "refusals" {
					missing := []public.MaintenanceExport{}
					for _, input := range all {
						if input.SourceIdentity != registry.Owners()[1].Key.AttachmentIdentity {
							missing = append(missing, input)
						}
					}
					AssertRefusal(t, port, result.Session, request.OperationID, "missing-owner", missing)
					reordered := []public.MaintenanceExport{}
					owners := registry.Owners()
					for j := len(owners) - 1; j >= 0; j-- {
						reordered = append(reordered, byKey[owners[j].Key]...)
					}
					AssertRefusal(t, port, result.Session, request.OperationID, "reordered-vector", reordered)
					duplicate := append(append([]public.MaintenanceExport{}, all...), byKey[owners[0].Key]...)
					AssertRefusal(t, port, result.Session, request.OperationID, "duplicate-owner", duplicate)
				}
				if len(modes) > 0 && modes[0] == "replay" {
					recovered, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, StateRequest(result.Session, request.OperationID))
					if err != nil || !reflect.DeepEqual(recovered.Commands, prepared.Commands) || !reflect.DeepEqual(recovered.Receipts, prepared.Receipts) {
						t.Fatal("six-owner preparation replay changed original", err)
					}
				}
				command := prepared.Commands[0]
				apply := public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
				applied, e := port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
				if e != nil {
					return e
				}
				if len(applied.Receipts) != 1 {
					t.Fatal("six-owner effect receipt missing")
				}
				if len(modes) > 0 && modes[0] == "replay" {
					replayed, err := port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
					if err != nil || !reflect.DeepEqual(replayed.Receipts, applied.Receipts) || !reflect.DeepEqual(replayed.Payload, applied.Payload) {
						t.Fatal("six-owner effect replay changed original", err)
					}
				}
			}
			t.Log("REACHED: all six real owner profiles staged and applied the complete ordered vector")
			return nil
		}
		if err = run(0); err != nil {
			t.Fatal(err)
		}
	})
}

// This arm exercises real N-provider issuance/receiving/framing without a native
// census. The six-owner arms separately cover core images and witness epochs.
func Framed(t *testing.T) {
	fixtures := []*ownerProfileFixture{}
	sources := []public.MaintenanceSource{}
	targets := []public.MaintenanceTarget{}
	for i := 0; i < 3; i++ {
		f := NewOwnerProfileFixture(t, false)
		fixtures = append(fixtures, f)
		if err := WithOwnerProfileProvider(t, f, func(port ProfilePort) error { f.PP = profilePrepare(t, port, f.PP); return nil }); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, f.PP.Sources...)
		targets = append(targets, f.PP.Session.Target)
	}
	manifest, err := public.MaintenanceManifestDigest("owner-profiles", sources, targets)
	if err != nil {
		t.Fatal(err)
	}
	begins := []public.MaintenanceRequest{}
	for _, f := range fixtures {
		f.PP.Sources = append([]public.MaintenanceSource{}, sources...)
		f.PP.Targets = append([]public.MaintenanceTarget{}, targets...)
		f.PP.Session.Plan.ManifestDigest = manifest
		f.PP.Prepare = false
		f.PP.Limit = 0
		f.PP.OperationID = "begin"
		begins = append(begins, f.PP)
	}
	if err = maintenance.CheckM0BeginRegistries(begins); err != nil {
		t.Fatal(err)
	}
	ports := map[maintenance.M0OwnerKey]ProfilePort{}
	results := map[maintenance.M0OwnerKey]public.MaintenanceResult{}
	var run func(int) error
	run = func(i int) error {
		if i < len(fixtures) {
			f := fixtures[i]
			return WithOwnerProfileProvider(t, f, func(port ProfilePort) error {
				result, e := port.Call(t.Context(), public.MethodMaintenanceSessionBegin, f.PP)
				if e != nil {
					return e
				}
				identity, e := sqliteguard.FileIdentity(f.Selected.DBPath)
				if e != nil {
					return e
				}
				key := maintenance.M0OwnerKey{OwnerID: "provider", AttachmentIdentity: identity}
				ports[key] = port
				results[key] = result
				return run(i + 1)
			})
		}
		registry, e := maintenance.BuildM0OwnerRegistry(sources, targets)
		if e != nil {
			return e
		}
		all := []public.MaintenanceExport{}
		for _, owner := range registry.Owners() {
			all = append(all, profileExports(t, ports[owner.Key], results[owner.Key], "image", sources)...)
		}
		for _, owner := range registry.Owners() {
			port := ports[owner.Key]
			result := results[owner.Key]
			request := public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: "prepare-evidence", Mode: "prepare", Inputs: all, Commands: []public.MaintenanceCommand{}}
			prepared, e := port.Call(t.Context(), public.MethodMaintenanceProgress, request)
			if e != nil {
				return fmt.Errorf("multi-provider prepare rejected: %w", e)
			}
			if len(prepared.Commands) != 1 || len(prepared.RequiredSources) != 3 {
				t.Fatal("multi-provider command missing registered sources")
			}
			recovered, e := port.Call(t.Context(), public.MethodMaintenanceSessionState, StateRequest(result.Session, request.OperationID))
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(prepared.Commands, recovered.Commands) || !reflect.DeepEqual(prepared.Receipts, recovered.Receipts) {
				t.Fatal("multi-provider preparation replay changed original")
			}
			missing := []public.MaintenanceExport{}
			omitted := registry.Owners()[0].Key.AttachmentIdentity
			for _, input := range all {
				if input.SourceIdentity != omitted {
					missing = append(missing, input)
				}
			}
			AssertRefusal(t, port, result.Session, request.OperationID, "missing-provider", missing)
			command := prepared.Commands[0]
			apply := public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
			applied, e := port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
			if e != nil {
				return e
			}
			replay, e := port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
			if e != nil {
				return e
			}
			if len(applied.Receipts) != 1 || !reflect.DeepEqual(applied.Receipts, replay.Receipts) || !reflect.DeepEqual(applied.Payload, replay.Payload) {
				t.Fatal("multi-provider apply replay changed original")
			}
		}
		t.Log("REACHED: three real provider sources, complete image/data/proof vector, framed prepare/apply and exact replay")
		return nil
	}
	if err = run(0); err != nil {
		t.Fatal(err)
	}
}

func AssertRefusal(t *testing.T, port ProfilePort, session public.MaintenanceSession, healthy, bad string, inputs []public.MaintenanceExport) {
	t.Helper()
	before, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, StateRequest(session, healthy))
	if err != nil {
		t.Fatal("healthy vector preparation not reached", err)
	}
	request := public.MaintenanceRequest{Version: 1, Session: session, OperationID: bad, Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
	if _, err = port.Call(t.Context(), public.MethodMaintenanceProgress, request); err == nil {
		t.Fatal("invalid six-owner vector retained command", bad)
	}
	refused, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, StateRequest(session, bad))
	if !PreparationAbsent(refused, err) {
		t.Fatal("refused six-owner vector has retained preparation", bad)
	}
	after, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, StateRequest(session, healthy))
	if err != nil || !reflect.DeepEqual(before.Checkpoints, after.Checkpoints) {
		t.Fatal("refused six-owner vector changed heads", bad, err)
	}
}
func profileAssertRetainedViews(t *testing.T, port ProfilePort, session public.MaintenanceSession, old []public.MaintenanceExport) {
	t.Helper()
	var image public.MaintenanceExport
	for _, input := range old {
		if input.Kind == "snapshot" && !strings.HasPrefix(input.SourceID, "adhoc:") {
			image = input
			break
		}
	}
	if image.SourceID == "" {
		t.Fatal("retained-view image control missing")
	}
	identity := profilePayload("unused", []any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest}).Digest
	data := "m0v:" + profilePayload("unused", []any{1, image.SourceID, "data", identity}).Digest
	proof := "m0v:" + profilePayload("unused", []any{1, image.SourceID, "session-proof", identity}).Digest
	foundData, foundProof := false, false
	request := StateRequest(session, "")
	for {
		result, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, request)
		if err != nil {
			t.Fatal("retained-view discovery refused", err)
		}
		foundData = foundData || result.SnapshotID == data
		foundProof = foundProof || result.SnapshotID == proof
		if result.NextCursor == "" {
			break
		}
		request.Cursor = result.NextCursor
	}
	if !foundData || foundProof {
		t.Fatal("native/provider proof discovery advertised stale proof or lost retained data")
	}
}

// State for an unknown operation is a successful metadata observation with no
// original command/receipt (sqliteguard/maintenance_read.go:95-110).

func PreparationAbsent(result public.MaintenanceResult, err error) bool {
	return err == nil && len(result.Commands) == 0 && len(result.Receipts) == 0
}
