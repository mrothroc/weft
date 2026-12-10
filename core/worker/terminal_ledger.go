package worker

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"wefthq.dev/weft/core/executor"
)

const workerDrainBudget = executor.TerminalDrainBudget

type deliveryLedgerEntry struct {
	task      string
	confirmed bool
	err       error
}

func (r *leaseRuns) registerDelivery(key, task string) {
	if task == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deliveries == nil {
		r.deliveries = make(map[string]deliveryLedgerEntry)
	}
	r.deliveries[key] = deliveryLedgerEntry{task: task}
}
func (r *leaseRuns) confirmDelivery(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.deliveries[key]; ok {
		d.confirmed = true
		d.err = nil
		r.deliveries[key] = d
	}
}
func (r *leaseRuns) failDelivery(key string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.deliveries[key]; ok && !d.confirmed {
		d.err = err
		r.deliveries[key] = d
	}
}
func (r *leaseRuns) undeliveredError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make(map[string]bool)
	for _, d := range r.deliveries {
		if !d.confirmed {
			names[d.task] = true
		}
	}
	if len(names) == 0 {
		return nil
	}
	tasks := make([]string, 0, len(names))
	for task := range names {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	return fmt.Errorf("undelivered terminal outcome for task(s): %s", strings.Join(tasks, ", "))
}
func withDeliveryError(original, delivery error) error {
	if delivery == nil {
		return original
	}
	return &deliveryRunError{errors.Join(original, delivery)}
}

func (r *leaseRuns) discardDelivery(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.deliveries, key)
}

type deliveryRunError struct{ error }

func (e *deliveryRunError) Error() string { return strings.ReplaceAll(e.error.Error(), "\n", "; ") }
func (e *deliveryRunError) Unwrap() error { return e.error }
