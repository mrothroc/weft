package adhoclease

import "context"

func CheckAuthorityForTest(s *Store, ctx context.Context, g Grant, mode Mode) error {
	return s.check(ctx, g, mode)
}
