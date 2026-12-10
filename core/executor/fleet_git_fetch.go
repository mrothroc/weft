package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

const fleetGitFetchedRef = "refs/weft/fleet/fetched"

func (a *FleetGitAdapter) FetchBase(ctx context.Context, run RunBinding, d FleetGitDescriptor) (source FleetGitSource, err error) {
	if err := fleetGitAuthority(ctx); err != nil {
		return FleetGitSource{}, err
	}
	if err := d.Validate(run, a.config.Endpoints); err != nil {
		return FleetGitSource{}, &FleetGitError{Code: FleetGitFetchFailed, Phase: "fetch", cause: err}
	}
	op, cancel := a.operation(ctx)
	defer cancel()
	defer func() {
		if lost := fleetGitAuthority(ctx); lost != nil {
			source, err = FleetGitSource{}, lost
		}
	}()

	root, err := fleetGitPrivateDirectory(a.config.CacheRoot)
	if err != nil {
		return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", err)
	}
	sourceURL, resultURL := a.config.Endpoints[d.SourceEndpointID], a.config.Endpoints[d.ResultEndpointID]
	format := fleetGitObjectFormat(d.BaseOID)
	cache, err := fleetGitPrivateDirectory(filepath.Join(root, effectDigest([]string{d.RepositoryID, sourceURL, resultURL, format})))
	if err != nil {
		return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", err)
	}
	unlock, err := lockWorktreeDirectoryFile(op.ctx, cache, "weft-fleet-cache.lock")
	if err != nil {
		return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", err)
	}
	defer unlock()
	common, err := a.prepareCache(op.ctx, cache, format, sourceURL, resultURL)
	if err != nil {
		return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", err)
	}
	scratch, remove, err := a.transferRepository(op.ctx, root, format)
	if err != nil {
		return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", err)
	}
	defer remove()

	// Only the scratch repository's refs and configuration are visible to
	// network Git. Its objects are installed directly in the private cache.
	objects := filepath.Join(common, "objects")
	for attempt := 1; ; attempt++ {
		result := a.run(op.ctx, scratch, objects, a.config.Transfer.TransferTimeout, "fetch",
			"--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-gc",
			"--", sourceURL, "+"+d.SourceRef+":"+fleetGitFetchedRef)
		if fleetGitCommandOK(result) {
			break
		}
		if attempt == a.config.Transfer.Attempts || !fleetGitRetryable(result) {
			return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", result.Err)
		}
		if err := op.backoff(a.config.Transfer.RetryBackoff); err != nil {
			return FleetGitSource{}, op.failure(FleetGitFetchFailed, "fetch", err)
		}
	}

	base := a.run(op.ctx, scratch, objects, a.config.Transfer.VerifyTimeout, "rev-parse", "--verify", d.BaseOID+"^{commit}")
	if fleetGitPlainExit(base, 128) {
		return FleetGitSource{}, op.failure(FleetGitBaseUnavailable, "verify", base.Err)
	}
	if !fleetGitCommandOK(base) {
		return FleetGitSource{}, op.failure(FleetGitVerifyFailed, "verify", base.Err)
	}
	if base.Stdout != d.BaseOID+"\n" {
		return FleetGitSource{}, op.failure(FleetGitBaseUnavailable, "verify", nil)
	}
	ancestry := a.run(op.ctx, scratch, objects, a.config.Transfer.VerifyTimeout, "merge-base", "--is-ancestor", d.BaseOID, fleetGitFetchedRef)
	if fleetGitPlainExit(ancestry, 1) {
		return FleetGitSource{}, op.failure(FleetGitBaseUnavailable, "verify", ancestry.Err)
	}
	if !fleetGitCommandOK(ancestry) {
		return FleetGitSource{}, op.failure(FleetGitVerifyFailed, "verify", ancestry.Err)
	}
	// Keep the base reachable between fetch and worktree allocation. A
	// subsequent same-grant fetch still proves reachability from fresh refs.
	pin := "refs/weft/fleet/bases/" + effectDigest([]string{d.ResultRef, d.BaseOID})
	if _, err := a.read(op.ctx, cache, "update-ref", pin, d.BaseOID); err != nil {
		return FleetGitSource{}, op.failure(FleetGitVerifyFailed, "verify", err)
	}
	return FleetGitSource{Repository: cache, BaseOID: d.BaseOID}, nil
}

func fleetGitPrivateDirectory(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil && !info.IsDir() {
		return "", errors.New("fleet Git directory is not a real directory")
	}
	physical, err := canonicalWorktreePath(path)
	if err != nil {
		return "", err
	}
	physical = filepath.FromSlash(physical)
	return physical, privateWorktreeDirectory(physical)
}

func fleetGitObjectFormat(oid string) string {
	if len(oid) == 64 {
		return "sha256"
	}
	return "sha1"
}

func (a *FleetGitAdapter) prepareCache(ctx context.Context, cache, format, source, result string) (string, error) {
	common := filepath.Join(cache, ".git")
	info, err := os.Lstat(common)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := a.read(ctx, cache, "init", "--template=", "--object-format="+format); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", errors.New("fleet Git cache has an invalid Git directory")
	}
	actual, err := a.read(ctx, cache, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-object-format")
	if err != nil {
		return "", err
	}
	if actual != common+"\n"+format {
		return "", errors.New("fleet Git cache repository or object format changed")
	}
	if _, err := fleetGitObjectDirectory(common); err != nil {
		return "", err
	}
	// Install both approved destinations for the existing engine observation.
	// Network commands themselves never use these aliases.
	for _, remote := range []struct{ key, url string }{
		{"remote.weft-fleet-source.url", source}, {"remote.weft-fleet-result.url", result},
	} {
		if _, err := a.read(ctx, cache, "config", "--local", "--replace-all", remote.key, remote.url); err != nil {
			return "", err
		}
	}
	return common, nil
}

func fleetGitObjectDirectory(common string) (string, error) {
	objects := filepath.Join(common, "objects")
	physical, err := filepath.EvalSymlinks(objects)
	if err != nil || physical != objects {
		return "", errors.New("fleet Git object directory is unavailable or aliased")
	}
	stat, err := os.Lstat(objects)
	if err != nil || !stat.IsDir() {
		return "", errors.New("fleet Git object directory is not a directory")
	}
	return objects, nil
}

func (a *FleetGitAdapter) transferRepository(ctx context.Context, root, format string) (string, func(), error) {
	scratch, err := os.MkdirTemp(root, "transfer-")
	if err != nil {
		return "", nil, err
	}
	remove := func() { _ = os.RemoveAll(scratch) }
	if _, err := a.read(ctx, scratch, "init", "--bare", "--template=", "--object-format="+format); err != nil {
		remove()
		return "", nil, err
	}
	return scratch, remove, nil
}
