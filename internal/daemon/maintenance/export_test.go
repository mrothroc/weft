package maintenance

import (
	"context"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensustest"
	"wefthq.dev/weft/internal/procidentity"
)

func CheckScopedProjectQuiescenceForTest(ctx context.Context, r ProjectCensusRequest, capture func(context.Context) (procidentity.IndependentTable, error), required []procidentity.NativeProcess) error {
	return projectcensustest.CheckScopedProjectQuiescenceForTest(ctx, censusRequest(r), capture, required)
}

var scopeNativeTableForTest = projectcensustest.ScopeNativeTable
