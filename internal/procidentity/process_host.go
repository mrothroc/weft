package procidentity

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type processHostSources struct {
	machine           func(context.Context) (string, error)
	boot              func(context.Context) (string, error)
	view              func(context.Context) (string, error)
	derivationVersion int
}

func ProcessHostIdentity(ctx context.Context) (public.ProcessHostIdentity, error) {
	return captureProcessHostIdentity(ctx, nativeProcessHostSources())
}

func processHostDigest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func processHostIdentityFromSources(ctx context.Context, sources processHostSources) (public.ProcessHostIdentity, error) {
	var zero public.ProcessHostIdentity
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	values := make([]string, 0, 3)
	for _, read := range []func(context.Context) (string, error){sources.machine, sources.boot, sources.view} {
		if read == nil {
			return zero, errors.New(processHostSourceUnavailable)
		}
		value, err := read(ctx)
		if err != nil {
			return zero, fmt.Errorf("%s: %w", processHostSourceUnavailable, err)
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return zero, errors.New("empty native process host source")
		}
		values = append(values, value)
	}
	scope := processHostDigest("process-host-scope-v1", values[0], values[2])
	bootDomain := "process-host-boot-v1"
	if sources.derivationVersion == public.ProcessHostDerivationDarwinBootSessionUUID {
		bootDomain = "process-host-boot-v2"
	}
	return public.ProcessHostIdentity{
		ScopeID: scope, BootID: processHostDigest(bootDomain, scope, values[1]), DerivationVersion: sources.derivationVersion,
	}, nil
}

// machineIdentityCache remembers a machine identity once a capture has read an
// acceptable value, for a source whose value cannot change while this process
// runs. Failures and blank answers are never remembered, so a capture after a
// failed read reads again and still fails closed if the source does. The read
// itself runs without the lock: a stalled read must not hold up a concurrent
// capture that has its own budget.
type machineIdentityCache struct {
	mu    sync.Mutex
	value string
}

func (c *machineIdentityCache) source(read func(context.Context) (string, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		c.mu.Lock()
		cached := c.value
		c.mu.Unlock()
		if cached != "" {
			return cached, nil
		}
		value, err := read(ctx)
		if err != nil {
			return value, err
		}
		if strings.TrimSpace(value) != "" {
			c.mu.Lock()
			if c.value == "" {
				c.value = value
			}
			value = c.value
			c.mu.Unlock()
		}
		return value, nil
	}
}

// processHostCaptureBudget bounds one capture of all three host sources.
const processHostCaptureBudget = 2 * time.Second

func captureProcessHostIdentity(ctx context.Context, sources processHostSources) (public.ProcessHostIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, processHostCaptureBudget)
	defer cancel()
	return processHostIdentityFromSources(ctx, sources)
}
