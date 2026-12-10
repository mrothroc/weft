package maintenance

import (
	"context"
	"os"
)

// LockCoordinatorFile takes an exclusive lock in a caller-owned private directory.
func LockCoordinatorFile(ctx context.Context, root *os.Root, name string) (func(), error) {
	return lockCohortFile(ctx, root, name)
}
