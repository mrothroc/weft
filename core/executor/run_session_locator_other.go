//go:build !linux && !darwin

package executor

// Native retained-session preparation needs descriptor-relative no-follow
// traversal; other platforms fail closed.

type RetainedSessionDir struct{}

func CheckRetainedSessionDirectory(source, runID, directory string) error {
	if err := ValidateRetainedSessionDirectory(source, runID, directory); err != nil {
		return err
	}
	return retainedSessionRefusal(nil)
}

func OpenRetainedSessionDirectory(source, runID, directory string, create bool) (*RetainedSessionDir, error) {
	return nil, CheckRetainedSessionDirectory(source, runID, directory)
}

func (d *RetainedSessionDir) Verify() error { return retainedSessionRefusal(nil) }
func (d *RetainedSessionDir) CreateFile(name string) (string, error) {
	return "", retainedSessionRefusal(nil)
}
func (d *RetainedSessionDir) Close() error { return nil }
