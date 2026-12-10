// Package hostlifetime ties a stdio peer to its serving host independently of requests.
package hostlifetime

import (
	"context"
	"os"
	"time"
)

const Env = "WEFT_HOST_LIFETIME_FD"
const DefaultGrace = time.Second

// Run consumes the boot descriptor before invoking fn. Host loss cancels fn,
// then forces exit after grace even when initialization or deferred cleanup is
// uncooperative. Grace is an argument so tests need no tight timing assertion.
func Run(ctx context.Context, fn func(context.Context) error, grace time.Duration) error {
	return run(ctx, fn, grace, os.Exit)
}

func run(ctx context.Context, fn func(context.Context) error, grace time.Duration, exit func(int)) error {
	f, err := consume()
	if err != nil {
		return err
	}
	if f == nil {
		return fn(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var byteRead [1]byte
		_, _ = f.Read(byteRead[:])
		// A local close after fn returned is not host loss. Any unexpected data or
		// read failure from this otherwise silent pipe is loss of the boot contract.
		select {
		case <-stop:
			return
		default:
		}
		cancel()
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-stop:
		case <-timer.C:
			select {
			case <-stop:
				return
			default:
			}
			exit(1)
		}
	}()
	defer func() { close(stop); _ = f.Close(); <-done }()
	return fn(ctx)
}
