package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"net"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

var (
	ErrProviderAuth        = errors.New("queue provider authentication failed")
	ErrProviderTimeout     = errors.New("queue provider timed out")
	ErrProviderUnavailable = errors.New("queue provider unavailable")
	ErrProviderInternal    = errors.New("queue provider internal error")
)

func classifyStoreError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, daemon.ErrLeaseConflict):
		return err
	case errors.Is(err, model.ErrConflict):
		return fmt.Errorf("%w: %w", daemon.ErrLeaseConflict, err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", ErrProviderTimeout, err)
	case isNetworkError(err):
		return fmt.Errorf("%w: %w", ErrProviderUnavailable, err)
	default:
		return fmt.Errorf("%w: %w", ErrProviderInternal, err)
	}
}

func isNetworkError(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}
