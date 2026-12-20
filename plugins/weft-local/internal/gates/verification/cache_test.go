package verification

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

func TestManagedPrefixCache(t *testing.T) {
	input, bin := prefixFixture(t, "pkg/code.go")
	cache := gatecache.Paths{Build: t.TempDir(), Mod: t.TempDir()}
	calls := 0
	input.PrepareCache = func(context.Context, string, string) (gatecache.Paths, error) {
		calls++
		return cache, nil
	}
	writeFile(t, filepath.Join(bin, "go"), fmt.Sprintf(`#!/bin/sh
test "$GOCACHE" = %q && test "$GOMODCACHE" = %q && test -z "$FIXTURE_OUTSIDE" || exit 9
echo "$1" >> %q
if [ "$1" = version ]; then echo 'go version go1.2.3 system/arch'; fi
`, cache.Build, cache.Mod, filepath.Join(bin, "calls")))
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !result.CheckSucceeded || calls != 1 || strings.TrimSpace(prefixCalls(t, bin)) != "version\nbuild\ntest" {
		t.Fatalf("managed prefix: %+v %v calls=%d", result, err, calls)
	}
	input.PrepareCache = func(context.Context, string, string) (gatecache.Paths, error) {
		return gatecache.Paths{}, errors.New("refused")
	}
	result, err = (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !result.Blocked || result.CheckSucceeded || len(result.Evidence) != 0 || strings.TrimSpace(prefixCalls(t, bin)) != "version\nbuild\ntest" {
		t.Fatalf("unsafe cache: %+v %v", result, err)
	}
}
