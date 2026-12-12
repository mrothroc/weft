package adhoclease

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
)

type recoveryCensusProbe struct {
	table func(context.Context) (procidentity.IndependentTable, error)
	boot  func() (time.Time, error)
}

// SetRecoveryCensusForTest supplies the process table and boot time for a plugin
// test. Call before using this attachment. The override is local to its store,
// including subsequent settlement effects, and unavailable in release binaries.
func (a *EffectAttachment) SetRecoveryCensusForTest(boot time.Time, table func(context.Context) (procidentity.IndependentTable, error)) {
	if !testing.Testing() {
		panic("recovery table fixtures require a Go test binary")
	}
	a.store.testRecoveryCensus = &recoveryCensusProbe{table: table, boot: func() (time.Time, error) { return boot, nil }}
}
