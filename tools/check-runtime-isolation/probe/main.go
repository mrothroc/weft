//go:build darwin || linux

// The offline isolation probe reuses process identity and bundled payload identity.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"time"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// baselineLimit bounds the verify baseline: the whole host process census plus
// owner records, so it grows with the host.
const baselineLimit = 16 << 20

type baseline struct {
	Census  []execproc.ProcessIdentity    `json:"census"`
	Records []runtimepath.RegisteredOwner `json:"records"`
}

type verifiedOwner struct {
	runtimepath.RegisteredOwner
	Verified         bool `json:"verified"`
	CurrentParentPID int  `json:"current_parent_pid"`
	ParentVerified   bool `json:"parent_verified"`
}

type verification struct {
	Records []verifiedOwner `json:"records"`
}

func liveOwner(record runtimepath.OwnerRecord, probe func(int) (procidentity.Identity, error)) bool {
	want, err := record.LiveIdentity()
	if err != nil {
		return false
	}
	live, err := probe(record.Owner.PID)
	// The gate has a canonical census birth, so uncertainty within the shared
	// roster tolerance is not sufficient to exclude an artifact.
	exact := err == nil && want.Matches(live) && live.Exe != "" && timefmt.Format(live.StartedAt) == record.Owner.Birth
	if os.Getenv("WEFT_ISOLATION_DIAGNOSTICS") == "1" {
		fmt.Fprintf(os.Stderr, "owner pid=%d want_birth=%s live_birth=%s want_exe=%q live_exe=%q exact=%v error=%v\n",
			record.Owner.PID, record.Owner.Birth, timefmt.Format(live.StartedAt), want.Exe, live.Exe, exact, err)
	}
	return exact
}

// parentEvidence reports facts, not ancestry. Recorded/current PPID equality
// belongs only to the checker's named eligibility predicate.
func parentEvidence(ctx context.Context, record runtimepath.OwnerRecord, live func(int) (procidentity.Identity, error), topology func(context.Context, int) (execproc.ProcessIdentity, error)) (int, bool) {
	if record.Version != 2 || record.Parent == nil {
		return 0, false
	}
	before, err := topology(ctx, record.Owner.PID)
	if err != nil || before.PID != record.Owner.PID || before.Birth != record.Owner.Birth || before.ParentPID <= 0 || before.Zombie {
		return 0, false
	}
	parentRecord := runtimepath.OwnerRecord{Owner: *record.Parent}
	if !liveOwner(parentRecord, live) {
		return 0, false
	}
	after, err := topology(ctx, record.Owner.PID)
	if err != nil || after.PID != before.PID || after.Birth != before.Birth || after.ParentPID != before.ParentPID || after.Zombie {
		return 0, false
	}
	if !liveOwner(parentRecord, live) || !liveOwner(record, live) || ctx.Err() != nil {
		return 0, false
	}
	return after.ParentPID, true
}

func verify(ctx context.Context, before, after []runtimepath.RegisteredOwner, probe func(int) (procidentity.Identity, error)) (verification, error) {
	all := map[string]runtimepath.RegisteredOwner{}
	for _, view := range append(append([]runtimepath.RegisteredOwner(nil), before...), after...) {
		if err := view.Record.Validate(); err != nil {
			return verification{}, err
		}
		if previous, ok := all[view.Path]; ok && !reflect.DeepEqual(previous, view) {
			return verification{}, errors.New("owner record or binding changed across command")
		}
		all[view.Path] = view
	}
	result := verification{Records: []verifiedOwner{}}
	for _, view := range all {
		if err := ctx.Err(); err != nil {
			return verification{}, err
		}
		verified := liveOwner(view.Record, probe)
		ppid, parentVerified := 0, false
		if verified {
			ppid, parentVerified = parentEvidence(ctx, view.Record, probe, (procidentity.ExecutionProbe{}).Capture)
			// Parent observation can outlive the owner. Neither arm may retain
			// a live verdict contradicted during those additional observations.
			verified = liveOwner(view.Record, probe)
		}
		result.Records = append(result.Records, verifiedOwner{RegisteredOwner: view, Verified: verified, CurrentParentPID: ppid, ParentVerified: parentVerified})
	}
	if err := ctx.Err(); err != nil {
		return verification{}, err
	}
	sort.Slice(result.Records, func(i, j int) bool {
		left, right := result.Records[i], result.Records[j]
		if left.Record.ID != right.Record.ID {
			return left.Record.ID < right.Record.ID
		}
		return left.Path < right.Path
	})
	return result, nil
}

func run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage:\n  probe baseline RUNTIME_ROOT\n  probe verify RUNTIME_ROOT < BASELINE_JSON\n  probe bundle-reference RUNTIME_ROOT\n  probe bundle-checksums RUNTIME_ROOT < CHECKSUMS_JSON\n(bundle commands accept but do not use RUNTIME_ROOT)")
	}
	layout := runtimepath.Layout{Root: args[1]}
	switch args[0] {
	case "bundle-reference", "bundle-checksums":
		return bundleOperation(args[0], input, output)
	case "baseline":
		census, err := (procidentity.ExecutionProbe{}).Census(ctx)
		if err != nil {
			return fmt.Errorf("pre-command process census: %w", err)
		}
		records, err := runtimepath.ReadOwners(layout)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(baseline{Census: census, Records: records})
	case "verify":
		var before baseline
		raw, err := io.ReadAll(io.LimitReader(input, baselineLimit+1))
		if err != nil {
			return err
		}
		if len(raw) > baselineLimit {
			return errors.New("baseline too large")
		}
		if err := jsonstrict.Decode(raw, &before, jsonstrict.WithMaxBytes(baselineLimit)); err != nil {
			return err
		}

		after, err := runtimepath.ReadOwners(layout)
		if err != nil {
			return err
		}
		result, err := verify(ctx, before.Records, after, procidentity.Probe)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(result)
	default:
		return errors.New("unknown probe operation")
	}
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
