//go:build !darwin && !linux

package procidentity

// probe has no implementation on platforms other than darwin and linux, so it
// reports ErrUnsupported. Callers must render the process state as "unknown"
// rather than assume liveness — we cannot rule out PID reuse here.
func probe(pid int) (Identity, error) {
	return Identity{}, ErrUnsupported
}
