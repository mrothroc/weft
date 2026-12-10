package daemonproto

import "wefthq.dev/weft/core/plugin/daemonproto"

func schedulerWireAcquisition() daemonproto.SchedulerAcquisition {
	return daemonproto.SchedulerAcquisition{AcquisitionID: "attempt-A", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: daemonproto.SchedulerLeaseRef{Token: "private-wire-token", Generation: "1"}}
}
