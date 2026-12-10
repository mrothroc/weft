package procidentity

import "wefthq.dev/weft/core/execproc"

// censusListError is called only when acquisition of the whole table fails,
// never for a row, boot/visibility proof, or capture error. Core validates the
// narrow errno class and keeps every other error fail-closed.
func censusListError(err error) error {
	marked := &execproc.CensusSnapshotUnavailableError{Err: err}
	if execproc.IsCensusSnapshotUnavailable(marked) {
		return marked
	}
	return err
}
