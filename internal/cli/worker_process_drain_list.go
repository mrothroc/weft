package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// ProcessDrainListingUnsupportedError never renders arbitrary decode text.
type ProcessDrainListingUnsupportedError struct {
	Provider string
	Err      error
}

func (e *ProcessDrainListingUnsupportedError) Error() string {
	return fmt.Sprintf("provider %s does not support process-drain listing", e.Provider)
}
func (e *ProcessDrainListingUnsupportedError) Unwrap() error { return e.Err }

func routeProcessDrainWorkerList(ctx context.Context, opted bool) (host.WorkerListResult, error) {
	router, cleanup, err := newOneShotDaemonRouter(projectRoot(), "worker list", host.MethodWorkerList)
	if err != nil {
		return host.WorkerListResult{}, err
	}
	defer cleanup()
	policy := capturedProcessDrainPolicy(router)
	if opted && !policy.HoldsUnknown {
		return host.WorkerListResult{}, &ProcessDrainListingUnsupportedError{Provider: policy.Provider}
	}
	var params any
	if opted {
		params = host.WorkerListParams{IncludeProcessDrains: true}
	}
	request, err := json.Marshal(params)
	if err != nil {
		return host.WorkerListResult{}, err
	}
	if _, err := host.DecodeWorkerListParams(request); err != nil {
		return host.WorkerListResult{}, err
	}
	var raw json.RawMessage
	err = routeDaemonMethod(ctx, router, "worker-operator", host.MethodWorkerList, params, &raw, func(err error) error { return err })
	if err != nil {
		var protocol *plugin.ProtocolError
		if opted && errors.As(err, &protocol) && (protocol.Code == "METHOD_NOT_FOUND" || protocol.ErrorKind() == "method_not_found" || protocol.ErrorKind() == "strict_json_upgrade_required") {
			return host.WorkerListResult{}, &ProcessDrainListingUnsupportedError{Provider: policy.Provider, Err: err}
		}
		return host.WorkerListResult{}, err
	}
	result, err := host.DecodeWorkerListResult(raw, opted)
	if err != nil {
		return result, err
	}
	for i := range result.Workers {
		for j := range result.Workers[i].ProcessDrains {
			d := &result.Workers[i].ProcessDrains[j]
			if d.State == "invalid_entry" {
				d.Provider = policy.Provider
			}
		}
	}
	return result, nil
}

var processDrainListingAdvertised = func() bool {
	return clusterCapabilities(projectRoot())[public.CapabilityProcessDrainHold]
}
var processDrainWorkerList = func(ctx context.Context) (host.WorkerListResult, error) {
	return routeProcessDrainWorkerList(ctx, true)
}

// normalizeProcessDrainListing merges diagnostic detail alongside the existing
// liveness table. No runtime marker is promoted into provider capacity proof.
func normalizeProcessDrainListing(entries []runtimeregistry.Entry, provider host.WorkerListResult) host.WorkerListResult {
	out := provider
	out.Workers = append([]host.WorkerListItem(nil), provider.Workers...)
	if out.Workers == nil {
		out.Workers = []host.WorkerListItem{}
	}
	indices := map[string]int{}
	for i, w := range out.Workers {
		indices[w.WorkerID] = i
	}
	for _, entry := range entries {
		i, ok := indices[entry.WorkerID]
		if !ok {
			i = len(out.Workers)
			indices[entry.WorkerID] = i
			out.Workers = append(out.Workers, host.WorkerListItem{WorkerID: entry.WorkerID, Source: "local"})
		}
		item := &out.Workers[i]
		if item.ProcessDrainMode == "" {
			item.ProcessDrainMode = "legacy_unproven"
		}
		if d := entry.LastProcessDrain; d != nil {
			// Retain a concrete legacy marker even when a fleet item merges with it.
			item.ProcessDrains = append(item.ProcessDrains, *d)
		}
	}
	return out
}
func renderProcessDrainListing(out io.Writer, result host.WorkerListResult) error {
	for _, w := range result.Workers {
		if w.ProcessDrainMode == "" {
			continue
		}
		if _, err := fmt.Fprintf(out, "process-drain worker=%s mode=%s\n", sanitizeCell(w.WorkerID), sanitizeCell(w.ProcessDrainMode)); err != nil {
			return err
		}
		for _, d := range w.ProcessDrains {
			if d.State == "invalid_entry" {
				if _, err := fmt.Fprintf(out, "  invalid process-drain entry; hold inventory incomplete entry_index=%d\n", *d.EntryIndex); err != nil {
					return err
				}
				continue
			}

			age := "unavailable"
			if d.HeldAt != nil && result.ObservedAt != nil && !result.ObservedAt.Before(*d.HeldAt) {
				age = result.ObservedAt.Sub(*d.HeldAt).Round(time.Second).String()
			}
			raw, err := json.Marshal(d)
			if err != nil {
				return err
			}
			if d.State == "held_unknown" || d.State == "workspace_retained" {
				if _, err := fmt.Fprintf(out, "  state=%s hold_id=%s hold_revision=%d age=%s evidence=%s\n", d.State, sanitizeCell(d.HoldID), d.HoldRevision, age, raw); err != nil {
					return err
				}
				continue
			}
			if _, err := fmt.Fprintf(out, "  state=%s age=%s evidence=%s\n", sanitizeCell(d.State), age, raw); err != nil {
				return err
			}
		}
	}
	return nil
}

func warnProcessDrainListingDiagnostics(out io.Writer, result host.WorkerListResult) error {
	for wi, w := range result.Workers {
		for _, d := range w.ProcessDrains {
			if d.State == "invalid_entry" {
				if _, err := fmt.Fprintf(out, "WARN process-drain listing provider=%s worker_index=%d entry_index=%d code=invalid_process_drain_entry\n", sanitizeCell(d.Provider), wi, *d.EntryIndex); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
