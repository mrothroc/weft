package maintenance

import (
	"errors"
	"os"
	"runtime"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func nativeCohortsSupported() bool { return runtime.GOOS == "darwin" || runtime.GOOS == "linux" }

// Platforms without native birth/census evidence cannot acquire M0 custody.
// Ordinary startup remains passive when there is no exclusion; retained or
// unreadable intent evidence still refuses startup. This creates no files and
// cannot produce a quiescence certificate or bypass an owner's native fence.
func unsupportedHostStartup(inputs ...runtimepath.Inputs) error {
	directory, err := hostDirectory(inputs...)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	index, err := readCohortIndex(root)
	if err != nil {
		return err
	}
	for id := range index.Intents {
		return refuse(id, "native cohort evidence unavailable")
	}
	return nil
}
