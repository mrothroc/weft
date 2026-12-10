//go:build !unix

package docregions

import (
	"context"
	"runtime"
)

func acquireRegistryLock(_ context.Context, _ string, _ bool) (func(), *Finding) {
	finding := operationalFinding(
		"lock_unsupported", RegistryPath, "", "Repository doc-region locking is not supported on "+runtime.GOOS+".",
		"Run doc-region operations on a supported Unix platform.",
	)
	return nil, &finding
}
