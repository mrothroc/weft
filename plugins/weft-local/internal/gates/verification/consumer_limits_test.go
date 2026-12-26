package verification

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// Time advances only inside the fake child. Both rules draw from the
// same ten seconds, including the second rule's two-second reservation.
func TestConsumerPairLimits(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.org/pairs\n")
	writeFile(t, filepath.Join(root, "b/x.go"), "package b\n")
	synctest.Test(t, func(t *testing.T) {
		spec := &consumerPolicySpec{Build: []string{"make"}, Rules: []consumerRule{
			{Package: "./b", Minimum: time.Second, Paths: []string{"a/"}},
			{Package: "./b", Run: "^TestB$/^child$", Minimum: 2 * time.Second, Paths: []string{"a/"}},
		}}
		in := VerificationInput{Root: root, report: newConsumerReport(spec)}
		in.report.selectPaths([]string{"a/1", "a/2"})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		end, _ := ctx.Deadline()
		var limits []time.Duration
		g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
			limits = append(limits, s.Timeout)
			time.Sleep(time.Second)
			if s.StdoutTee != nil {
				for _, event := range [][2]string{{"start", ""}, {"run", "TestB"}, {"run", "TestB/child"}, {"pass", "TestB/child"}, {"pass", "TestB"}, {"pass", ""}} {
					if _, err := fmt.Fprintf(s.StdoutTee, "{\"Action\":%q,\"Package\":\"b\",\"Test\":%q}\n", event[0], event[1]); err != nil {
						t.Fatal(err)
					}
				}
			}
			return execproc.Result{Class: execproc.Success}
		}}
		ev, err := g.runConsumers(ctx, in, spec, end)
		if err != nil || ev.Blocked || !slices.Equal(limits, []time.Duration{7 * time.Second, 7 * time.Second, 6 * time.Second, 7 * time.Second}) || time.Until(end) != 6*time.Second {
			t.Fatal(ev, err, limits)
		}
		for i, row := range in.report.Rules {
			if len(row.Events) != 2 || row.Events[1].Sequence != 2*i+2 || row.Events[1].Passed != 1 {
				t.Fatal(row)
			}
		}
	})
}
