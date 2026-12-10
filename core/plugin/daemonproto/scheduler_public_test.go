package daemonproto_test

import (
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

func TestSchedulerWireVectors(t *testing.T) { conformancetest.RunSchedulerWire(t) }
