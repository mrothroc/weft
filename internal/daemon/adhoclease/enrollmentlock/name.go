package enrollmentlock

import "path/filepath"

// Name binds the owner control to its guarded store beside that store.
func Name(path string) string { return filepath.Base(path) + "-enrollment.lock" }
