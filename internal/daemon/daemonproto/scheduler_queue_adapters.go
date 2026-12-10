// Host queue adapters keep host queue semantics separate from the public wire records.
package daemonproto

import (
	"maps"
	"slices"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"
)

// The adapters preserve values without granting or checking execution authority.
// WorkItemToWire copies a queue value into the owned wire record.
func WorkItemToWire(x queuecontract.WorkItem) daemonproto.WorkItem {
	return daemonproto.WorkItem{Key: x.Key, Kind: x.Kind, Engine: x.Engine, Priority: x.Priority, Payload: slices.Clone(x.Payload), Metadata: maps.Clone(x.Metadata)}
}

// WorkItemFromWire copies a wire record into a host queue value.
func WorkItemFromWire(x daemonproto.WorkItem) queuecontract.WorkItem {
	return queuecontract.WorkItem{Key: x.Key, Kind: x.Kind, Engine: x.Engine, Priority: x.Priority, Payload: slices.Clone(x.Payload), Metadata: maps.Clone(x.Metadata)}
}

// FrontierWindowToWire copies a queue selection scope to the wire.
func FrontierWindowToWire(x queuecontract.FrontierWindow) daemonproto.FrontierWindow {
	return daemonproto.FrontierWindow{IDs: slices.Clone(x.IDs)}
}

// FrontierWindowFromWire copies a wire selection scope for the queue.
func FrontierWindowFromWire(x daemonproto.FrontierWindow) queuecontract.FrontierWindow {
	return queuecontract.FrontierWindow{IDs: slices.Clone(x.IDs)}
}

// SchedulerAcquisitionFromLease captures the queue-issued authority fields.
func SchedulerAcquisitionFromLease(w queuecontract.WorkLease) daemonproto.SchedulerAcquisition {
	return daemonproto.SchedulerAcquisition{AcquisitionID: w.AcquisitionID, TaskID: w.Item.Key, RepoRoot: w.RepoRoot, ProviderNamespace: w.ProviderNamespace, Lease: daemonproto.SchedulerLeaseRef{Token: w.LeaseToken, Generation: w.Generation}}
}

// BindLease applies a captured acquisition without changing the work value.
func BindLease(a daemonproto.SchedulerAcquisition, w queuecontract.WorkLease) queuecontract.WorkLease {
	w.AcquisitionID, w.Generation, w.ProviderNamespace, w.RepoRoot, w.LeaseToken = a.AcquisitionID, a.Lease.Generation, a.ProviderNamespace, a.RepoRoot, a.Lease.Token
	return w
}

// SchedulerWorkLeaseToWire encodes a queue grant without publishing its authority rules.
func SchedulerWorkLeaseToWire(w queuecontract.WorkLease) daemonproto.SchedulerWorkLease {
	return daemonproto.SchedulerWorkLease{Version: 1, Acquisition: SchedulerAcquisitionFromLease(w), LeaseToken: w.LeaseToken, Item: WorkItemToWire(w.Item), ExpiresAt: w.ExpiresAt, Attempt: w.Attempt}
}

// SchedulerWorkLeaseFromWire maps an already validated wire grant into the host queue value.
func SchedulerWorkLeaseFromWire(w daemonproto.SchedulerWorkLease) queuecontract.WorkLease {
	return BindLease(w.Acquisition, queuecontract.WorkLease{LeaseToken: w.LeaseToken, Item: WorkItemFromWire(w.Item), ExpiresAt: w.ExpiresAt, Attempt: w.Attempt})
}
