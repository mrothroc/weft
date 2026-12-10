package cliartifact

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ledgerEnv asks for one record per CLI-driver acquisition, for measuring what
// acquisitions cost a gate. The outermost owner fixes the request; it then travels
// in a sidecar beside the go shim and beside every handoff manifest, so processes
// whose environment was rebuilt, and nested go test runs through the shim, still record.
const ledgerEnv = "WEFT_TEST_CLI_DRIVER_LEDGER"
const ledgerSidecar = "driver-ledger.json"

type driverEntry string

const (
	entryCLIExecutable driverEntry = "CLIExecutable"
	entryCompile       driverEntry = "RunCLICompile"
)

type acquisitionRecord struct {
	PID           int    `json:"pid"`
	Binary        string `json:"binary"`
	Entry         string `json:"entry"`
	Kind          string `json:"kind"`
	Outcome       string `json:"outcome"`
	StartUnixNano int64  `json:"start_unix_ns"`
	DurationNano  int64  `json:"duration_ns"`
}

type ledgerRequest struct {
	Ledger string `json:"ledger"`
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkLedgerPath keeps the ledger out of the checkout and out of weft state: an
// absolute path, not under the repository and with no ".weft" component once its
// existing parent's symlinks are resolved. That refuses every weft state directory,
// the real ~/.weft included, without looking up a home directory: under run-isolated
// $HOME is the per-run HOME, and the isolation checker watches only that one.
func checkLedgerPath(path, repo string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", unsupported(ledgerEnv + " must be an absolute path")
	}
	path = filepath.Clean(path)
	resolved := path
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			rel, _ := filepath.Rel(dir, path)
			resolved = filepath.Join(real, rel)
			break
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	repos := []string{}
	if repo != "" {
		repos = append(repos, filepath.Clean(repo))
		if real, err := filepath.EvalSymlinks(repo); err == nil {
			repos = append(repos, real)
		}
	}
	for _, candidate := range []string{path, resolved} {
		for _, part := range strings.Split(candidate, string(filepath.Separator)) {
			// Case-insensitive volumes (the macOS default) also name ~/.weft as .WEFT.
			if strings.EqualFold(part, ".weft") {
				return "", unsupported(ledgerEnv + " must not be inside a .weft directory")
			}
		}
		for _, r := range repos {
			if within(candidate, r) {
				return "", unsupported(ledgerEnv + " must be outside the repository")
			}
		}
	}
	return path, nil
}

func writeLedgerSidecar(root *os.Root, ledger string) error {
	raw, err := json.Marshal(ledgerRequest{Ledger: ledger})
	if err != nil {
		return err
	}
	return root.WriteFile(ledgerSidecar, raw, 0600)
}

func readLedgerSidecar(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ledgerSidecar)) // #nosec G703 -- the private owner directory of this invocation.
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var request ledgerRequest
	if err := json.Unmarshal(raw, &request); err != nil || !filepath.IsAbs(request.Ledger) {
		return "", unsupported("unreadable CLI driver ledger request")
	}
	return request.Ledger, nil
}

// handoffLedger resolves the ledger an acquisition under manifest must write ("" for none).
func handoffLedger(manifest string) (string, error) {
	if manifest == "" {
		return "", nil
	}
	return readLedgerSidecar(filepath.Dir(manifest))
}

// ownerLedger decides an invocation's ledger. The shim reads the record its owner
// left beside it and never its environment; an outer owner takes the variable, or
// inherits the request of a handoff it runs under.
func ownerLedger(isShim bool, self string, environment []string, repo string) (string, error) {
	if isShim {
		return readLedgerSidecar(filepath.Dir(self))
	}
	if requested := environmentValue(environment, ledgerEnv); requested != "" {
		return checkLedgerPath(requested, repo)
	}
	return handoffLedger(environmentValue(environment, contextEnv))
}

func invocationLedger(isShim bool, self, cwd string) (string, error) {
	return ownerLedger(isShim, self, os.Environ(), repositoryRoot(cwd))
}

func repositoryRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.work")); err == nil {
			return d
		}
		if parent := filepath.Dir(d); parent == d {
			return dir
		}
	}
}

// recordAcquisition records every call, early failures included, once a ledger is
// requested; a requested ledger that cannot be resolved or written fails the call.
func recordAcquisition(entry driverEntry, kind DriverDelta, acquire func() (string, error)) (string, error) {
	ledger, err := handoffLedger(os.Getenv(contextEnv))
	if err != nil || ledger == "" {
		if err != nil {
			return "", err
		}
		return acquire()
	}
	start := time.Now()
	path, err := acquire()
	record := acquisitionRecord{PID: os.Getpid(), Binary: filepath.Base(os.Args[0]), Entry: string(entry), Kind: string(kind),
		Outcome: "ok", StartUnixNano: start.UnixNano(), DurationNano: time.Since(start).Nanoseconds()}
	if err != nil {
		record.Outcome = "error"
	}
	if writeErr := appendRecord(ledger, record); writeErr != nil {
		return "", errors.Join(err, writeErr)
	}
	return path, err
}

func appendRecord(ledger string, record acquisitionRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	file, err := openLedger(ledger)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = unsupported("CLI driver ledger is not a regular file")
	}
	if err == nil {
		// One write per record: O_APPEND keeps concurrent writers' lines whole.
		var n int
		n, err = file.Write(append(line, '\n'))
		if err == nil && n != len(line)+1 {
			err = io.ErrShortWrite
		}
	}
	return errors.Join(err, file.Close())
}
