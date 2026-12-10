package executor

import "fmt"

// SetInventoryNames sets construction-time eligibility without removing named
// execution capabilities. An empty list selects no automatic executors.
func (r *ExecutorRegistry) SetInventoryNames(names []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	inventory := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := r.executors[name]; !ok {
			return fmt.Errorf("inventory executor %q is not loaded", name)
		}
		inventory[name] = struct{}{}
	}
	r.inventory = inventory
	return nil
}

func (r *ExecutorRegistry) inventoryMemberLocked(name string) bool {
	if r.inventory == nil {
		return true
	}
	_, ok := r.inventory[name]
	return ok
}

// InventoryNames returns the eligible automatic-selection population. Explicit
// name validation uses RegisteredNames instead. Returned names are detached.
func (r *ExecutorRegistry) InventoryNames() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.executors))
	for name := range r.executors {
		if r.inventoryMemberLocked(name) {
			names = append(names, name)
		}
	}
	return names
}
