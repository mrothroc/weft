package logsink

import "path/filepath"

// CaptureReceiptSuffix keeps collector metadata outside the registry's *.json
// namespace, including when an older binary enumerates the shared directory.
const CaptureReceiptSuffix = ".capture-receipt"

// GeneratedPaths inventories both current siblings and the pending generation/
// loss-receipt artifacts. Derivation is shared by pre-spawn and actual writers.
func GeneratedPaths(path string, backups int) []string {
	if backups < 0 {
		backups = DefaultMaxBackups
	}
	paths := []string{path, CrashPath(path), path + CaptureReceiptSuffix, path + CaptureReceiptSuffix + ".tmp", filepath.Dir(path)}
	for n := 0; n <= backups; n++ {
		p := path
		if n > 0 {
			p = backupPath(path, n)
		}
		paths = append(paths, p, p+GenerationSuffix, p+GenerationSuffix+".tmp")
	}
	paths = append(paths, CrashPath(path)+GenerationSuffix, CrashPath(path)+GenerationSuffix+".tmp")
	full := append([]string(nil), paths...)
	for _, p := range full {
		paths = append(paths, filepath.Base(p))
	}
	return paths
}
