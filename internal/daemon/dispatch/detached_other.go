//go:build !darwin

package dispatch

import "context"

func observeDetached(ctx context.Context) (context.Context, func() *DetachedWarning) {
	return ctx, nil
}
