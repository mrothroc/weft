package executor

// Equal reports whether the options carry the same workspace inputs and run
// identity. It compares fleet descriptors by value when both are present.
func (p ProvisionOpts) Equal(other ProvisionOpts) bool {
	sameFleet := p.FleetGit == nil && other.FleetGit == nil ||
		p.FleetGit != nil && other.FleetGit != nil && *p.FleetGit == *other.FleetGit
	return p.Run.Equal(other.Run) && sameFleet &&
		p.RunID == other.RunID && p.Lease == other.Lease && p.Mode == other.Mode &&
		p.RepoURL == other.RepoURL && p.Branch == other.Branch && p.TaskID == other.TaskID &&
		p.WorkspaceURI == other.WorkspaceURI && p.WorkspaceSHA256 == other.WorkspaceSHA256 &&
		p.PatchURI == other.PatchURI && p.PatchSHA256 == other.PatchSHA256
}

// ProvisionOptsFromLease is the sole TaskContract-to-ProvisionOpts projection for
// both RunnerRuntime and WorkflowRunner. It copies workspace inputs and the captured
// acquisition reference; it does not acquire or validate lease authority.
func ProvisionOptsFromLease(lease TaskLease) ProvisionOpts {
	var fleet *FleetGitDescriptor
	if lease.FleetGit != nil {
		descriptor := *lease.FleetGit
		fleet = &descriptor
	}
	return ProvisionOpts{
		Run:             lease.Run,
		FleetGit:        fleet,
		RunID:           lease.Run.RunID,
		Lease:           LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
		Mode:            WorkspaceMode(lease.Contract.WorkspaceMode),
		RepoURL:         lease.Contract.RepoURL,
		Branch:          lease.Contract.Branch,
		TaskID:          lease.TaskID,
		WorkspaceURI:    lease.Contract.WorkspaceURI,
		WorkspaceSHA256: lease.Contract.WorkspaceSHA256,
		PatchURI:        lease.Contract.PatchURI,
		PatchSHA256:     lease.Contract.PatchSHA256,
	}
}
