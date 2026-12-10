package cli

import (
	"errors"
	"github.com/spf13/cobra"
	"testing"
	"time"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestWorkerStartUnsafeSecretDiagnostic(t *testing.T) {
	admissionProject(t, "claude", true)
	_ = withTempRuntimeRegistry(t)
	t.Setenv("WEFT_API_TOKEN", "short")
	old := spawnHeadlessWorker
	defer func() { spawnHeadlessWorker = old }()
	effects := 0
	spawnHeadlessWorker = func(string, []string, string, time.Time, runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		effects++
		return nil, errors.New("unexpected producer effect")
	}
	err := runWorkerStartDetached(&cobra.Command{}, runtimepath.CaptureProcess())
	var unsafe *redaction.UnsafeSecretError
	const want = "INVALID_PARAMS: unsafe_secret (too_short): configured secrets must contain at least 8 bytes. Unset an unused secret or replace it with a supported provider-issued value; do not pad it."
	if !errors.As(err, &unsafe) || err.Error() != want || effects != 0 {
		t.Fatalf("missing typed CLI diagnostic/no-effect refusal: %v effects=%d", err, effects)
	}
}
