package executor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// PushResult creates exactly the result ref for this acquisition. A ref
// observed after a failed write is recovery evidence. Only a successful
// create receipt and matching read-back confirm publication.
func (a *FleetGitAdapter) PushResult(ctx context.Context, run RunBinding, d FleetGitDescriptor, checkout string, push FleetGitPush) error {
	return a.pushResult(ctx, run, d, checkout, push, nil)
}

func (a *FleetGitAdapter) pushResult(ctx context.Context, run RunBinding, d FleetGitDescriptor, checkout string, push FleetGitPush, recordCreate func(context.Context) error) (err error) {
	if err := fleetGitAuthority(ctx); err != nil {
		return err
	}
	if err := d.Validate(run, a.config.Endpoints); err != nil {
		return &FleetGitError{Code: FleetGitResultRefRefused, Phase: "push", cause: err}
	}
	if push.Ref != d.ResultRef || push.Force || push.Delete || !fleetGitOID(push.HeadOID) || len(push.HeadOID) != len(d.BaseOID) {
		return &FleetGitError{Code: FleetGitResultRefRefused, Phase: "push"}
	}
	op, cancel := a.operation(ctx)
	defer cancel()
	defer func() {
		if lost := fleetGitAuthority(ctx); lost != nil {
			err = lost
		}
	}()

	objects, err := a.resultObjects(op.ctx, checkout, d.BaseOID, push.HeadOID)
	if err != nil {
		return op.failure(FleetGitVerifyFailed, "verify", err)
	}
	root, err := fleetGitPrivateDirectory(a.config.CacheRoot)
	if err != nil {
		return op.failure(FleetGitPushFailed, "push", err)
	}
	scratch, remove, err := a.transferRepository(op.ctx, root, fleetGitObjectFormat(d.BaseOID))
	if err != nil {
		return op.failure(FleetGitPushFailed, "push", err)
	}
	defer remove()

	destination := a.config.Endpoints[d.ResultEndpointID]
	remoteHead, err := a.resultHead(op.ctx, scratch, destination, push.Ref)
	if err != nil {
		return op.failure(FleetGitVerifyFailed, "verify", err)
	}
	if remoteHead != "" {
		return op.failure(FleetGitResultRefRefused, "push", nil)
	}
	for attempt := 1; ; attempt++ {
		if err := fleetGitAuthority(op.ctx); err != nil {
			return op.failure(FleetGitPushFailed, "push", err)
		}
		result := a.run(op.ctx, scratch, objects, a.config.Transfer.TransferTimeout, "push",
			"--porcelain", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease="+push.Ref+":",
			"--", destination, push.HeadOID+":"+push.Ref)
		if fleetGitProcessUncertain(result.Err) {
			return op.failure(FleetGitPushUnconfirmed, "push", result.Err)
		}
		switch fleetGitPushStatus(result.Stdout, push) {
		case '=':
			return op.failure(FleetGitResultRefRefused, "push", result.Err)
		case '!':
			if fleetGitAuthority(op.ctx) == nil && !result.StdoutTruncated {
				return op.failure(FleetGitResultRefRefused, "push", result.Err)
			}
		case '*':
			if fleetGitCommandOK(result) {
				if recordCreate != nil {
					if err := recordCreate(op.ctx); err != nil {
						return op.failure(FleetGitPushUnconfirmed, "push", err)
					}
				}
				head, err := a.resultHead(op.ctx, scratch, destination, push.Ref)
				if err != nil || head != push.HeadOID {
					return op.failure(FleetGitPushUnconfirmed, "verify", err)
				}
				return nil
			}
		}
		if lost := fleetGitAuthority(ctx); lost != nil {
			return lost
		}
		// Before another write, determine whether the previous attempt could
		// already have created the ref. Never adopt an equal ref on a guess.
		head, err := a.resultHead(op.ctx, scratch, destination, push.Ref)
		if err != nil || head != "" {
			return op.failure(FleetGitPushUnconfirmed, "push", errors.Join(result.Err, err))
		}
		if attempt == a.config.Transfer.Attempts || !fleetGitRetryable(result) {
			return op.failure(FleetGitPushFailed, "push", result.Err)
		}
		if err := op.backoff(a.config.Transfer.RetryBackoff); err != nil {
			return op.failure(FleetGitPushFailed, "push", err)
		}
	}
}

// readResult only inspects the exact pinned ref in a private Git repository.
func (a *FleetGitAdapter) readResult(ctx context.Context, intent fleetPublicationIntent) (string, error) {
	d := intent.Descriptor
	if err := d.Validate(intent.Run, a.config.Endpoints); err != nil {
		return "", err
	}
	if a.endpointDigest(d) != intent.EndpointDigest {
		return "", errors.New("fleet Git endpoint configuration changed")
	}
	op, cancel := a.operation(ctx)
	defer cancel()
	root, err := fleetGitPrivateDirectory(a.config.CacheRoot)
	if err != nil {
		return "", err
	}
	scratch, remove, err := a.transferRepository(op.ctx, root, fleetGitObjectFormat(d.BaseOID))
	if err != nil {
		return "", err
	}
	defer remove()
	return a.resultHead(op.ctx, scratch, a.config.Endpoints[d.ResultEndpointID], d.ResultRef)
}

func (a *FleetGitAdapter) resultObjects(ctx context.Context, checkout, base, head string) (string, error) {
	if !filepath.IsAbs(checkout) {
		return "", errors.New("fleet result checkout must be absolute")
	}
	snapshot, err := a.read(ctx, checkout, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || snapshot != head {
		return "", errors.Join(errors.New("fleet result does not match the checked-out commit"), err)
	}
	if _, err := a.read(ctx, checkout, "merge-base", "--is-ancestor", base, head); err != nil {
		return "", err
	}
	common, err := a.read(ctx, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(common) || strings.ContainsAny(common, "\r\n") {
		return "", errors.New("fleet result Git common directory is invalid")
	}
	return fleetGitObjectDirectory(common)
}

func (a *FleetGitAdapter) resultHead(ctx context.Context, reader, destination, ref string) (string, error) {
	result := a.run(ctx, reader, "", a.config.Transfer.VerifyTimeout, "ls-remote", "--refs", "--exit-code", "--", destination, ref)
	if err := fleetGitAuthority(ctx); err != nil {
		return "", err
	}
	if fleetGitPlainExit(result, 2) && result.Stdout == "" {
		return "", nil
	}
	if !fleetGitCommandOK(result) {
		return "", &FleetGitError{Code: FleetGitVerifyFailed, Phase: "verify", cause: result.Err}
	}
	oid, advertised, ok := strings.Cut(strings.TrimSuffix(result.Stdout, "\n"), "\t")
	if !ok || advertised != ref || !fleetGitOID(oid) {
		return "", errors.New("fleet result advertisement is invalid")
	}
	return oid, nil
}

func fleetGitPushStatus(output string, push FleetGitPush) byte {
	for line := range strings.SplitSeq(output, "\n") {
		if len(line) < 3 || line[1] != '\t' {
			continue
		}
		refspec, _, _ := strings.Cut(line[2:], "\t")
		if refspec == push.HeadOID+":"+push.Ref {
			return line[0]
		}
	}
	return 0
}
