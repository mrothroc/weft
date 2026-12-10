package cliexec

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/gitcompat"
)

// LaunchGitCompatibilityError reports a failed check on an older-labelled build,
// not proof that the build lacks a feature or that upgrading repairs the refusal.
type LaunchGitCompatibilityError struct {
	DetectedVersion        string
	RequiredCapability     string
	UpstreamFeatureVersion string
	Reason                 string
}

func (e *LaunchGitCompatibilityError) Error() string {
	return fmt.Sprintf("engine launch refused: push URL verification failed with Git %s. This build may lack empty-value push URL reset support, introduced upstream in Git %s. Use a build with that support and inspect explicit push URL entries and URL rewrites. Upgrading alone may not resolve this refusal; every destination must still verify as denied. Push protection remains enabled.", e.DetectedVersion, e.UpstreamFeatureVersion)
}

func (*LaunchGitCompatibilityError) Unwrap() error { return errLaunchGit }

func diagnoseLaunchGit(run func([]string, ...string) (string, error), baseline []string, original error) error {
	if errors.Is(original, context.Canceled) || errors.Is(original, context.DeadlineExceeded) {
		return original
	}
	output, err := run(baseline, "--version")
	if err != nil {
		// The mismatch was established before this optional diagnosis.
		if errors.Is(err, context.Canceled) {
			return err
		}
		return original
	}
	version, ok := gitcompat.ParseVersion(output)
	if !ok {
		return original
	}
	minimum := [3]int{2, 46, 0}
	older := false
	for i, part := range version {
		if part != minimum[i] {
			older = part < minimum[i]
			break
		}
	}
	if !older {
		return original
	}
	normalized := func(parts [3]int) string {
		values := make([]string, 3)
		for i, part := range parts {
			values[i] = strconv.Itoa(part)
		}
		return strings.Join(values, ".")
	}
	return &LaunchGitCompatibilityError{DetectedVersion: normalized(version), RequiredCapability: "empty_value_push_url_reset", UpstreamFeatureVersion: normalized(minimum), Reason: "push_url_verification_failed_on_older_git"}
}
