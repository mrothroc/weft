package roster

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/workerlabels"
)

// TestLocationFromLabels proves LOCATION is derived from taxonomy labels ONLY,
// never from the worker_id: every case uses an id that shares no substring with
// its expected location, so a worker_id-parsing implementation would fail.
func TestLocationFromLabels(t *testing.T) {
	const thisHost = "host-this"
	cases := []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{
			name:   "cloud class -> cloud",
			labels: map[string]string{workerlabels.LabelClass: workerlabels.ClassCloud},
			want:   LocationCloud,
		},
		{
			name:   "self-hosted on this host -> local",
			labels: map[string]string{workerlabels.LabelClass: workerlabels.ClassSelfHosted, workerlabels.LabelHost: thisHost},
			want:   LocationLocal,
		},
		{
			name:   "self-hosted on another host -> remote",
			labels: map[string]string{workerlabels.LabelClass: workerlabels.ClassSelfHosted, workerlabels.LabelHost: "host-other"},
			want:   LocationRemote,
		},
		{
			name:   "self-hosted with empty host -> remote (never falsely local)",
			labels: map[string]string{workerlabels.LabelClass: workerlabels.ClassSelfHosted, workerlabels.LabelHost: ""},
			want:   LocationRemote,
		},
		{
			name:   "self-hosted with absent host -> remote",
			labels: map[string]string{workerlabels.LabelClass: workerlabels.ClassSelfHosted},
			want:   LocationRemote,
		},
		{
			name:   "unknown class -> remote",
			labels: map[string]string{workerlabels.LabelClass: "martian"},
			want:   LocationRemote,
		},
		{
			name:   "absent class -> remote",
			labels: map[string]string{"region": "us-east-1"},
			want:   LocationRemote,
		},
		{
			name:   "nil labels -> remote",
			labels: nil,
			want:   LocationRemote,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LocationFromLabels(tc.labels, thisHost); got != tc.want {
				t.Fatalf("LocationFromLabels(%v) = %q, want %q", tc.labels, got, tc.want)
			}
		})
	}
}

// TestFleetRow_RendersFromLabels covers the per-cell rendering: cloud MODE is
// the em-dash placeholder, shape/state come from labels/status, and a
// self-hosted headless remote worker keeps its raw mode.
func TestFleetRow_RendersFromLabels(t *testing.T) {
	const thisHost = "host-this"

	cloud := FleetRow("job-9f8e", map[string]string{
		workerlabels.LabelClass: workerlabels.ClassCloud,
		workerlabels.LabelShape: workerlabels.ShapeEphemeralSandbox,
		workerlabels.LabelMode:  workerlabels.ModeHeadless, // ignored for cloud
	}, "active", thisHost)
	if cloud.Location != LocationCloud {
		t.Errorf("cloud location = %q, want %q", cloud.Location, LocationCloud)
	}
	if cloud.Mode != fleetModePlaceholder {
		t.Errorf("cloud mode = %q, want placeholder %q", cloud.Mode, fleetModePlaceholder)
	}
	if cloud.Shape != workerlabels.ShapeEphemeralSandbox {
		t.Errorf("cloud shape = %q, want %q", cloud.Shape, workerlabels.ShapeEphemeralSandbox)
	}
	if cloud.State != StateUnknown {
		t.Errorf("cloud state = %q, want %q", cloud.State, StateUnknown)
	}

	remote := FleetRow("worker-7e5f", map[string]string{
		workerlabels.LabelClass: workerlabels.ClassSelfHosted,
		workerlabels.LabelHost:  "host-other",
		workerlabels.LabelShape: workerlabels.ShapePersistentProject,
		workerlabels.LabelMode:  workerlabels.ModeHeadless,
	}, "", thisHost)
	if remote.Location != LocationRemote {
		t.Errorf("remote location = %q, want %q", remote.Location, LocationRemote)
	}
	if remote.Mode != workerlabels.ModeHeadless {
		t.Errorf("remote mode = %q, want %q", remote.Mode, workerlabels.ModeHeadless)
	}
	if remote.State != StateUnknown {
		t.Errorf("remote state (empty status) = %q, want %q", remote.State, StateUnknown)
	}

	// A garbage mode on a non-cloud worker must NOT coerce to foreground.
	bogus := FleetRow("worker-x", map[string]string{
		workerlabels.LabelClass: workerlabels.ClassSelfHosted,
		workerlabels.LabelHost:  "host-other",
		workerlabels.LabelMode:  "banana",
	}, "idle", thisHost)
	if bogus.Mode != StateUnknown {
		t.Errorf("bogus mode = %q, want %q (NOT coerced to foreground)", bogus.Mode, StateUnknown)
	}
	if bogus.Shape != StateUnknown {
		t.Errorf("absent-shape = %q, want %q", bogus.Shape, StateUnknown)
	}
}

// TestMerge_DedupLocalWins asserts a worker present in BOTH the local roster and
// the fleet appears exactly once, and the LOCAL (identity-verified) row wins.
func TestMerge_DedupLocalWins(t *testing.T) {
	local := []Row{
		{WorkerID: "worker-dup", Location: LocationLocal, Mode: "foreground", State: StateAlive, Shape: "persistent_project"},
	}
	fleet := []Row{
		// Same id, but a stale fleet echo claiming remote + dead.
		{WorkerID: "worker-dup", Location: LocationRemote, Mode: "headless", State: "dead", Shape: "ephemeral_sandbox"},
		{WorkerID: "worker-solo", Location: LocationCloud, Mode: "—", State: "active", Shape: "ephemeral_sandbox"},
	}
	merged := Merge(local, fleet)
	if len(merged) != 2 {
		t.Fatalf("merged has %d rows, want 2 (dedup): %+v", len(merged), merged)
	}
	byID := map[string]Row{}
	for _, r := range merged {
		if _, dup := byID[r.WorkerID]; dup {
			t.Fatalf("duplicate row for %s", r.WorkerID)
		}
		byID[r.WorkerID] = r
	}
	if got := byID["worker-dup"]; got.Location != LocationLocal || got.State != StateAlive {
		t.Fatalf("dedup kept fleet row, want local: %+v", got)
	}
}

// TestMerge_LocalAndCloudDistinctLocationFromLabels is the ACCEPTANCE test: a
// merged roster with a local self-hosted worker + a cloud worker (+ a remote
// self-hosted worker) renders DISTINCT LOCATIONs sourced from labels, not
// worker_id. The worker_ids are chosen to share no location-encoding substring
// so a worker_id-parsing implementation cannot pass.
func TestMerge_LocalAndCloudDistinctLocationFromLabels(t *testing.T) {
	const thisHost = "host-this"

	// The local pool row, as Build would produce it from the runtime registry:
	// a self-hosted worker on THIS host, LOCATION=local.
	localRows := []Row{
		{WorkerID: "aaa-111", Location: LocationLocal, Mode: "foreground", State: StateAlive, Shape: "persistent_project"},
	}

	// The C2 fleet: a platform-managed cloud worker and a self-hosted worker on
	// another machine, built purely from labels via FleetRow.
	fleetRows := []Row{
		FleetRow("bbb-222", map[string]string{
			workerlabels.LabelClass: workerlabels.ClassCloud,
			workerlabels.LabelShape: workerlabels.ShapeEphemeralSandbox,
		}, "active", thisHost),
		FleetRow("ccc-333", map[string]string{
			workerlabels.LabelClass: workerlabels.ClassSelfHosted,
			workerlabels.LabelHost:  "host-other",
			workerlabels.LabelShape: workerlabels.ShapePersistentProject,
			workerlabels.LabelMode:  workerlabels.ModeHeadless,
		}, "active", thisHost),
	}

	merged := Merge(localRows, fleetRows)
	if len(merged) != 3 {
		t.Fatalf("merged has %d rows, want 3: %+v", len(merged), merged)
	}

	loc := map[string]string{}
	for _, r := range merged {
		if r.WorkerID == "" {
			t.Fatalf("merged roster contains a blank/junk row: %+v", merged)
		}
		loc[r.WorkerID] = r.Location
	}

	if loc["aaa-111"] != LocationLocal {
		t.Errorf("local self-hosted worker LOCATION = %q, want %q", loc["aaa-111"], LocationLocal)
	}
	if loc["bbb-222"] != LocationCloud {
		t.Errorf("cloud worker LOCATION = %q, want %q", loc["bbb-222"], LocationCloud)
	}
	if loc["ccc-333"] != LocationRemote {
		t.Errorf("remote self-hosted worker LOCATION = %q, want %q", loc["ccc-333"], LocationRemote)
	}

	// The headline distinction: local vs cloud are DISTINCT and both derived
	// from labels (the ids share no location substring).
	if loc["aaa-111"] == loc["bbb-222"] {
		t.Fatalf("local and cloud workers must have DISTINCT LOCATIONs; both = %q", loc["aaa-111"])
	}
}

func TestFleetRow_EvidenceAndReachability(t *testing.T) {
	for _, token := range []string{"reachable", "stale", "absent", "unknown", "", "future", "Reachable", "reachable ", "healthy", "unhealthy", "online", "alive", "dead"} {
		t.Run(token, func(t *testing.T) {
			want := "unknown"
			switch token {
			case "reachable", "stale", "absent":
				want = token
			}
			row := FleetRow("worker", map[string]string{
				workerlabels.LabelClass: workerlabels.ClassSelfHosted,
				workerlabels.LabelHost:  "this-host",
			}, token, "this-host")
			var output map[string]string
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &output); err != nil {
				t.Fatal(err)
			}
			if row.State != want || row.Location != LocationLocal || output["evidence_level"] != "remote_reported" {
				t.Fatalf("fleet status %q: got %s, want %s / local / remote_reported", token, raw, want)
			}
		})
	}
	if rows := Merge(nil, nil); len(rows) != 0 {
		t.Fatalf("empty listing invented an absent worker: %+v", rows)
	}
}
