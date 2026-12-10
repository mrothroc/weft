package roster

import (
	"sort"

	"wefthq.dev/weft/internal/workerlabels"
)

const (
	// LocationRemote is a self-managed worker running on a DIFFERENT machine
	// than this host (class=self-hosted, host!=this host).
	LocationRemote = "remote"

	// LocationCloud is a platform-managed worker (class=cloud). Its launch
	// mode is not meaningful to an operator, so its MODE renders as the
	// em-dash placeholder.
	LocationCloud = "cloud"

	// fleetModePlaceholder is the MODE cell for a platform-managed (cloud)
	// worker: there is no operator-facing launch mode to report.
	fleetModePlaceholder = "—"
)

// LocationFromLabels derives a fleet worker's LOCATION from its taxonomy labels
// WITHOUT parsing the worker_id (the id is opaque; only labels are load-bearing):
//
//   - class=cloud                             -> cloud (platform-managed)
//   - class=self-hosted, host == thisHost     -> local (this machine)
//   - class=self-hosted, host != thisHost     -> remote (another machine),
//     including an ABSENT/empty host: a fleet row that does not positively
//     report this host is never claimed as local (this host's real workers come
//     from the identity-verified local runtime registry and win the merge dedup)
//   - any other / absent class                -> remote (a fleet row we cannot
//     localize is, by definition, not in this machine's local pool)
//
// thisHost is the current machine's hostname (workerlabels.Hostname()).
func LocationFromLabels(labels map[string]string, thisHost string) string {
	switch labels[workerlabels.LabelClass] {
	case workerlabels.ClassCloud:
		return LocationCloud
	case workerlabels.ClassSelfHosted:
		if host := labels[workerlabels.LabelHost]; host != "" && host == thisHost {
			return LocationLocal
		}
		return LocationRemote
	default:
		return LocationRemote
	}
}

// FleetRow builds one roster Row from a fleet worker's taxonomy labels and
// fleet-reported status. LOCATION is derived from labels via LocationFromLabels;
// MODE, STATE and SHAPE render from labels/status. It is the fleet-side sibling
// of the runtime-registry-backed rows Build produces, so both flow through the
// same renderer.
//
//   - Mode: the em-dash placeholder for cloud (platform-managed, no launch
//     mode); otherwise the raw labels[mode] when it is a valid launch mode,
//     else "unknown". (It deliberately does NOT run workerlabels.NormalizeMode,
//     which would coerce an absent/garbage value to "foreground" and misreport.)
//   - Shape: the raw labels[shape] value (persistent_project / ephemeral_sandbox),
//     symmetric with the local roster's raw shape rendering; "unknown" when absent.
//   - State: the provider-reported reachability status; "unknown" when
//     omitted or unrecognized. Evidence stays remote even for a same-host label.
func FleetRow(workerID string, labels map[string]string, status, thisHost string) Row {
	location := LocationFromLabels(labels, thisHost)
	return Row{
		WorkerID:      workerID,
		Location:      location,
		Mode:          fleetMode(labels, location),
		State:         fleetState(status),
		EvidenceLevel: EvidenceRemoteReported,
		Shape:         fleetShape(labels),
	}
}

// fleetMode renders the MODE cell for a fleet row (see FleetRow).
func fleetMode(labels map[string]string, location string) string {
	if location == LocationCloud {
		return fleetModePlaceholder
	}
	switch labels[workerlabels.LabelMode] {
	case workerlabels.ModeForeground, workerlabels.ModeHeadless:
		return labels[workerlabels.LabelMode]
	default:
		return StateUnknown
	}
}

// fleetShape renders the SHAPE cell for a fleet row from the raw labels[shape],
// falling back to "unknown" so a labelless row never leaves a blank cell.
func fleetShape(labels map[string]string) string {
	if s := labels[workerlabels.LabelShape]; s != "" {
		return s
	}
	return StateUnknown
}

// fleetState accepts only the provider's explicit snapshot classification.
// Timestamps and legacy status values cannot establish qualifying contact.
func fleetState(status string) string {
	switch status {
	case "reachable", "stale", "absent", StateUnknown:
		return status
	default:
		return StateUnknown
	}
}

// Merge combines the local runtime registry and fleet rows by opaque worker
// ID. Every local entry takes precedence, including dead and unknown entries.
// The result is sorted by worker ID for stable output.
func Merge(local, fleet []Row) []Row {
	seen := make(map[string]struct{}, len(local))
	merged := make([]Row, 0, len(local)+len(fleet))
	for _, r := range local {
		seen[r.WorkerID] = struct{}{}
		merged = append(merged, r)
	}
	for _, r := range fleet {
		if _, dup := seen[r.WorkerID]; dup {
			continue
		}
		seen[r.WorkerID] = struct{}{}
		merged = append(merged, r)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].WorkerID < merged[j].WorkerID })
	return merged
}
