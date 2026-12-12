package moduleproxy

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// listTags is the injectable seam for published nested-module tag discovery.
// With remote false it reads only local tags so the pre-commit --check-sums
// path works offline. With remote true it also reads origin's tags through
// git ls-remote; --refresh-sums is the explicit publication step, so a remote
// failure there is fatal rather than a silent fallback.
var listTags = func(repo string, remote bool) (map[string]struct{}, error) {
	var (
		out []byte
		err error
	)
	if remote {
		out, err = git(repo, "ls-remote", "--tags", "origin")
	} else {
		out, err = git(repo, "tag", "--list")
	}
	if err != nil {
		return nil, err
	}
	tags := make(map[string]struct{})
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if remote {
			if len(fields) < 2 {
				continue
			}
			fields = fields[1:]
		}
		if len(fields) == 0 {
			continue
		}
		name := strings.TrimPrefix(fields[0], "refs/tags/")
		if name == "" || strings.HasSuffix(name, "^{}") {
			continue
		}
		tags[name] = struct{}{}
	}
	return tags, nil
}

// publicationTag is the Git tag that publishes a nested module version, e.g.
// "core/v0.3.1".
func publicationTag(subdir, version string) string {
	return subdir + "/" + version
}

// nextUnpublished returns the next patch version that is not already tagged,
// the bump a maintainer must make when a changed nested tree is published. The
// caller has already validated that version is canonical and stable.
func nextUnpublished(subdir, version string, tags map[string]struct{}) string {
	mm := semver.MajorMinor(version)
	patch, err := strconv.Atoi(strings.TrimPrefix(version, mm+"."))
	if err != nil {
		return version
	}
	for {
		patch++
		candidate := fmt.Sprintf("%s.%d", mm, patch)
		if _, published := tags[publicationTag(subdir, candidate)]; !published {
			return candidate
		}
	}
}

// publishedVersionChange describes why a required nested-module version can no
// longer be refreshed. An empty reason means the version is unpublished, or is
// published and byte-identical to the staged tree, so a refresh is safe. A tag
// that exists on origin but not locally cannot be compared; that is reported
// as published so the caller refuses rather than guessing.
func publishedVersionChange(repo, scratch, stagedBase, subdir, version string, tags map[string]struct{}) (string, error) {
	ref := publicationTag(subdir, version)
	if _, published := tags[ref]; !published {
		return "", nil
	}
	commit, err := git(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "is published on origin but not available locally to compare", nil
	}
	publishedProxy := filepath.Join(scratch, "published", subdir)
	if err := pack(repo, nil, strings.TrimSpace(string(commit)), subdir, version, publishedProxy, time.Unix(0, 0)); err != nil {
		return "", err
	}
	stagedZip, stagedMod, err := moduleHashes(stagedBase)
	if err != nil {
		return "", err
	}
	publishedBase := filepath.Join(publishedProxy, rootModule+"/"+subdir, "@v", version)
	publishedZip, publishedMod, err := moduleHashes(publishedBase)
	if err != nil {
		return "", err
	}
	if stagedZip != publishedZip || stagedMod != publishedMod {
		return "is already published at tag " + ref + " and the staged tree differs", nil
	}
	return "", nil
}

// publicationTags merges the local tags with origin's tags when the caller
// requires the remote check. remoteCheck is false for --check-sums.
func publicationTags(repo string, remoteCheck bool) (map[string]struct{}, error) {
	tags, err := listTags(repo, false)
	if err != nil {
		return nil, fmt.Errorf("list local nested-module tags: %w", err)
	}
	if !remoteCheck {
		return tags, nil
	}
	remote, err := listTags(repo, true)
	if err != nil {
		return nil, fmt.Errorf("origin unavailable for git ls-remote (explicit publication step must not guess): %w", err)
	}
	for tag := range remote {
		tags[tag] = struct{}{}
	}
	return tags, nil
}

// checkPublished refuses a refresh when a changed nested module's required
// version is already tagged; the maintainer must bump to the next version.
func checkPublished(repo, scratch, stagedBase, subdir, version, path string, tags map[string]struct{}) error {
	reason, err := publishedVersionChange(repo, scratch, stagedBase, subdir, version, tags)
	if err != nil {
		return err
	}
	if reason == "" {
		return nil
	}
	return fmt.Errorf("%w: %s %s %s; bump to %s in go.mod, go.work and go.sum before running %s",
		ErrCheckout, path, version, reason, nextUnpublished(subdir, version, tags), refreshTarget)
}
