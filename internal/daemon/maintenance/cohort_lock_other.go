//go:build !unix

package maintenance

import (
	"context"
	"os"
)

func lockCohortFile(_ context.Context, _ *os.Root, _ string) (func(), error) {
	return nil, refuse("", "native coordinator locks unavailable")
}
