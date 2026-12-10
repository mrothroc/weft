package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// worker_stop.go implements `weft worker stop <id>|--all`: an IDENTITY-VERIFIED
// SIGTERM of local pool workers. Before signalling a recorded worker it confirms
// the live process holding that PID is genuinely the SAME process the runtime
// registry recorded. The identity PROBE is internal/procidentity — the SAME probe
// `weft worker list` uses — so liveness and kill-authorization can never disagree.
// This defeats PID reuse (a recycled PID now owned by an unrelated process is never
// signalled) and, on Linux, closes the probe->kill TOCTOU via pidfd (see
// runtimeregistry.SignalTermStable). Local workers only; we own their PID.
// remote workers are out of scope (design §3/§8).

// newRuntimeRegistryForCLI opens the invocation-captured runtime workers
// registry. Overridable so tests can point at a temp dir without touching the
// real ~/.weft.
var newRuntimeRegistryForCLI = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

// stopTerminateFn verifies identity and, on a match, delivers SIGTERM in a
// PID-reuse-safe way. It prefers the platform's reuse-stable path (Linux pidfd);
// where that is unsupported (darwin, or an old kernel) it falls back to
// verify-then-kill-by-PID using the shared sendSignalFn primitive. Overridable for
// tests.
//
// Returns (verdict, delivered, err): delivered is true only when a SIGTERM was
// actually sent. A non-nil err is an ambiguous failure (fail closed: no signal, no
// prune); VerdictUncertain likewise signals nothing and prunes nothing. VerdictGone
// (the fallback probe returned procidentity.ErrProcessGone) signals nothing but
// authorizes pruning the stale entry.
var stopTerminateFn = func(entry runtimeregistry.Entry) (runtimeregistry.Verdict, bool, error) {
	verdict, delivered, err := runtimeregistry.SignalTermStable(entry)
	if !errors.Is(err, runtimeregistry.ErrUnsupportedPlatform) {
		return verdict, delivered, err
	}
	// Fallback for platforms without a reuse-stable handle: verify via the shared
	// procidentity probe, and only on a match kill by PID via the shared primitive.
	verdict = entry.VerifyLive()
	if verdict != runtimeregistry.VerdictMatch {
		return verdict, false, nil
	}
	if serr := sendSignalFn(entry.PID); serr != nil {
		return runtimeregistry.VerdictMatch, false, serr
	}
	return runtimeregistry.VerdictMatch, true, nil
}

var workerStopCmd = &cobra.Command{
	Use:   "stop [WORKER_ID]",
	Short: "Stop local worker(s) with an identity-verified SIGTERM",
	Long: "Send SIGTERM to a local pool worker after verifying the live process is " +
		"genuinely the recorded worker (matching its kernel process start time), so a " +
		"recycled PID owned by an unrelated process is never signalled. Pass a WORKER_ID " +
		"to stop one worker, or --all to reap every local pool member.",
	Args: cobra.MaximumNArgs(1),
	RunE: unboundInvocation,
}

func runWorkerStop(cmd *cobra.Command, args []string, all bool, inputs runtimepath.Inputs) error {
	switch {
	case all && len(args) > 0:
		return fmt.Errorf("pass either a WORKER_ID or --all, not both")
	case !all && len(args) == 0:
		return fmt.Errorf("a WORKER_ID is required (or use --all)")
	}

	reg, err := newRuntimeRegistryForCLI(inputs)
	if err != nil {
		return fmt.Errorf("open worker runtime registry: %w", err)
	}
	out := cmd.OutOrStdout()

	if !all {
		entry, err := reg.Read(args[0])
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("unknown local worker %q in runtime root %q", args[0], reg.RuntimeRoot())
			}
			return fmt.Errorf("read local worker %q: %w", args[0], err)
		}
		return stopOne(reg, entry, out)
	}

	entries, err := reg.List()
	if err != nil {
		return fmt.Errorf("list local workers: %w", err)
	}
	if len(entries) == 0 {
		_, err := fmt.Fprintf(out, "no local workers in runtime root %q\n", reg.RuntimeRoot())
		return err
	}
	var firstErr error
	for _, entry := range entries {
		if err := stopOne(reg, entry, out); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// stopOne runs the identity-verified stop for a single registry entry. Prune
// decisions are conservative (fail closed): prune ONLY on a definitive verdict —
// a PID-reuse mismatch (a live process provably not our worker) or a definitively
// gone process (VerdictGone, kill(pid,0)==ESRCH / pidfd_open ESRCH). Every
// uncertain path — transient/permission probe failure, unsupported platform —
// leaves the entry and signals nothing, so a possibly-live worker is never
// pruned.
func stopOne(reg *runtimeregistry.Registry, entry runtimeregistry.Entry, out io.Writer) error {
	verdict, delivered, err := stopTerminateFn(entry)
	if err != nil {
		// A Match with an error means identity was verified but the SIGTERM
		// delivery itself failed — distinct from "could not verify identity".
		if verdict == runtimeregistry.VerdictMatch {
			_, ferr := fmt.Fprintf(out, "worker %s: verified but failed to signal (%v)\n", entry.WorkerID, err)
			return ferr
		}
		_, ferr := fmt.Fprintf(out, "worker %s: cannot verify (%v); not signalling\n", entry.WorkerID, err)
		return ferr
	}

	switch verdict {
	case runtimeregistry.VerdictMatch:
		if !delivered {
			_, ferr := fmt.Fprintf(out, "worker %s: verified but no signal delivered\n", entry.WorkerID)
			return ferr
		}
		_, ferr := fmt.Fprintf(out, "stopping worker %s (pid %d)\n", entry.WorkerID, entry.PID)
		return ferr
	case runtimeregistry.VerdictMismatch:
		if rerr := reg.Remove(entry.WorkerID); rerr != nil {
			return rerr
		}
		_, ferr := fmt.Fprintf(out, "worker %s no longer running (pid reused); pruned stale entry\n", entry.WorkerID)
		return ferr
	case runtimeregistry.VerdictGone:
		if rerr := reg.Remove(entry.WorkerID); rerr != nil {
			return rerr
		}
		_, ferr := fmt.Fprintf(out, "worker %s no longer running (process gone); pruned stale entry\n", entry.WorkerID)
		return ferr
	default: // VerdictUncertain
		_, ferr := fmt.Fprintf(out, "worker %s: cannot verify identity; not signalling\n", entry.WorkerID)
		return ferr
	}
}
