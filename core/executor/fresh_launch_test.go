package executor

import (
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
)

func TestFreshLaunchEvidence(t *testing.T) {
	for _, change := range []string{"control", "missing", "not started", "unjoined", "uncertain", "wrong leader", "missing birth", "stale", "multiple"} {
		t.Run(change, func(t *testing.T) {
			ctx := WithAttemptDrain(t.Context())
			d := AttemptDrainFromContext(ctx)
			d.invocation = 1
			n := uuid.NewString()
			e := execproc.ProcessEvidence{Nonce: n, Joined: true, DrainKnown: true, Leader: execproc.ProcessIdentity{Nonce: n, PID: 42, Group: 42, Birth: "birth"}}
			if err := d.Register(ctx, n); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "not started":
				e.NotStarted = true
			case "unjoined":
				e.Joined = false
			case "uncertain":
				e.DrainKnown = false
			case "wrong leader":
				e.Leader.Nonce = uuid.NewString()
			case "missing birth":
				e.Leader.Birth = ""
			case "stale":
				d.invocation++
			case "multiple":
				if err := d.Register(ctx, uuid.NewString()); err != nil {
					t.Fatal(err)
				}
			}
			if change != "missing" {
				if err := d.Finished(ctx, e); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if change == "control" {
				want = n
			}
			if got := d.freshLaunchNonce(); got != want {
				t.Fatalf("nonce %q, want %q", got, want)
			}
		})
	}
}
