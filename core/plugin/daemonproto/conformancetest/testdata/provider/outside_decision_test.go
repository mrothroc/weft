package provider

import (
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

func TestOutsideDecisionPublicContract(t *testing.T) { conformancetest.RunOutsideDecisionWire(t) }
