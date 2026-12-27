//go:build unix

package dispatch_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/daemon/runcomposition"
)

func TestBindingAdmissionReplayFrozen(t *testing.T) {
	write := func(root, value string) {
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(strings.Replace(adhoctest.Workflow, "auto: true", "auto: true, value: "+value, 1)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("pool", func(t *testing.T) {
		d, _, q := safetyFixture(t)
		d.LocalEnqueuer = q
		d.Enqueuer = nil
		d.Registry = preflightRegistry(t, nil, "engine")
		v := &configuredValidator{}
		d.GateContextValidator = v
		write(d.ProjectRoot, "original")
		a, err := safetyPrepare(t.Context(), d, false, "frozen")
		if err != nil {
			t.Fatal(err)
		}
		out, err := a.submit(t.Context())
		a.finalize(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		write(d.ProjectRoot, "changed")
		b, err := safetyPrepare(t.Context(), d, false, "frozen")
		if err != nil {
			t.Fatal(err)
		}
		replay, err := b.submit(t.Context())
		b.finalize(t.Context())
		if err != nil || out.run != replay.run || q.count() != 1 || q.requests[0].Workflow == nil || !strings.Contains(q.requests[0].Workflow.ProcessYAML, "value: original") || v.calls == 0 {
			t.Fatalf("replay=%+v err=%v queue=%+v calls=%d", replay, err, q.requests, v.calls)
		}
	})
	t.Run("adhoc", func(t *testing.T) {
		root, engine, _, a, d := adhoctest.New(t, true)
		v := &configuredValidator{}
		d.GateContextValidator = v
		caps := a.Capabilities.(runcomposition.Capabilities)
		caps.GateContexts = v
		a.Capabilities = caps
		write(root, "original")
		svc := dispatch.NewService(d)
		in := adhoctest.Input()
		in.AdmissionKey = "frozen"
		first, err := svc.Dispatch(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		calls := len(engine.Roots())
		write(root, "changed")
		replay, err := svc.Dispatch(t.Context(), in)
		if !errors.Is(err, dispatch.ErrDispatchReplay) || replay.RunID != first.RunID || calls != len(engine.Roots()) || v.calls == 0 {
			t.Fatalf("replay=%+v err=%v calls=%d", replay, err, v.calls)
		}
	})
}
