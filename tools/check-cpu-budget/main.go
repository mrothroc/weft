//go:build darwin || linux

// check-cpu-budget coordinates participating local checks, not arbitrary machine processes.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

// admissionAttempts counts normal admission tries so a test can prove a waiter
// blocks instead of polling. It is inert in production.
var admissionAttempts atomic.Int64

// defaultSlots is the configured slot count when WEFT_CHECK_CPU_SLOTS is unset.
// legacySlots is what a namespace without a stamp runs: pre-protocol helpers use two.
const (
	defaultSlots = 2
	legacySlots  = 2
)

const (
	slotsVariable   = "WEFT_CHECK_CPU_SLOTS"
	namespaceFormat = "/tmp/weft-check-cpu-v1-%s"
	protocolLock    = "protocol.lock"
	stampFile       = "slots"
	stampPrefix     = "weft-check-cpu slots="
	invalidSlots    = "CPU limiter: " + slotsVariable + " must be a positive integer"
	mismatchFormat  = "CPU limiter: checks on this host are running with %s CPU slots, but this check is configured for %s (" + slotsVariable + "); set the same value for every repository on this host, or wait until they finish"
	malformedFormat = "CPU limiter: unreadable slot stamp in %s; it is rewritten when no check holds a slot"
	docRegionFlag   = "-doc-region"
)

// slotsAndBudget is the host-wide arithmetic every participating copy shares
// (protocol rule R0): for cpus > 2, effective slots times the per-slot budget never
// exceeds cpus-2. A caller GOMAXPROCS or -p (0 when unset) only lowers the budget.
func slotsAndBudget(cpus, configured, callerGOMAXPROCS, callerP int) (int, int) {
	effective := min(configured, max(1, cpus-2))
	budget := max(1, (cpus-2)/effective)
	for _, limit := range []int{callerGOMAXPROCS, callerP} {
		if limit > 0 && limit < budget {
			budget = limit
		}
	}
	return effective, budget
}

// canonicalCount parses a positive decimal without sign or leading zeros, the only
// spelling of slot counts in settings and stamps.
func canonicalCount(value string) (int, bool) {
	if value == "" || value[0] == '0' || strings.Trim(value, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	return n, err == nil
}

// slotIndex reports whether name is a canonical slot file ("0", "1", ...).
func slotIndex(name string) (int, bool) {
	if name == "0" {
		return 0, true
	}
	return canonicalCount(name)
}

func stampContent(slots string) string { return stampPrefix + slots + "\n" }

func parseStamp(data []byte) (int, bool) {
	body, ok := strings.CutPrefix(string(data), stampPrefix)
	if !ok {
		return 0, false
	}
	if body, ok = strings.CutSuffix(body, "\n"); !ok {
		return 0, false
	}
	return canonicalCount(body)
}

type refusal struct{ message string }

func (r *refusal) Error() string { return r.message }

func splitFlags(value string) ([]string, error) {
	var words []string
	for value = strings.TrimSpace(value); value != ""; value = strings.TrimSpace(value) {
		if value[0] == '\'' || value[0] == '"' {
			end := strings.IndexByte(value[1:], value[0])
			if end < 0 {
				return nil, errors.New("unterminated GOFLAGS quote")
			}
			words = append(words, value[1:end+1])
			value = value[end+2:]
		} else {
			end := strings.IndexFunc(value, unicode.IsSpace)
			if end < 0 {
				end = len(value)
			}
			words = append(words, value[:end])
			value = value[end:]
		}
	}
	return words, nil
}

func quoteFlag(word string) (string, error) {
	if word != "" && !strings.ContainsAny(word, " \t\n\r") && word[0] != '\'' && word[0] != '"' {
		return word, nil
	}
	for _, q := range []string{"'", "\""} {
		if !strings.Contains(word, q) {
			return q + word + q, nil
		}
	}
	return "", errors.New("cannot quote GOFLAGS word containing both quote styles")
}

// parseFlags returns the GOFLAGS words other than -p and the strictest caller -p
// (0 when absent).
func parseFlags(value string) ([]string, int, error) {
	words, err := splitFlags(value)
	if err != nil {
		return nil, 0, err
	}
	var kept []string
	strictest := 0
	for i := 0; i < len(words); i++ {
		word := words[i]
		if word == "-p" || strings.HasPrefix(word, "-p=") {
			raw := strings.TrimPrefix(word, "-p=")
			if word == "-p" {
				i++
				if i >= len(words) {
					return nil, 0, errors.New("GOFLAGS -p needs a value")
				}
				raw = words[i]
			}
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 {
				return nil, 0, errors.New("GOFLAGS -p must be positive")
			}
			if strictest == 0 || n < strictest {
				strictest = n
			}
		} else {
			kept = append(kept, word)
		}
	}
	return kept, strictest, nil
}

func renderFlags(kept []string, budget int) (string, error) {
	words := append(append([]string{}, kept...), fmt.Sprintf("-p=%d", budget))
	for i := range words {
		var err error
		if words[i], err = quoteFlag(words[i]); err != nil {
			return "", err
		}
	}
	return strings.Join(words, " "), nil
}

// Slot files are never unlinked: replacing a locked inode would permit overbooking.
// acquire admits through protocol rule R2: under protocol.lock it checks the stamp
// against every held slot, then takes one of slots 0..effective-1. When every slot is
// held it names the holders, blocks in the kernel on all of them at once, keeps the
// first grant, and applies rule R3 under protocol.lock before returning.
func acquire(root string, configured, effective int, signals <-chan os.Signal) (*os.File, int, error) {
	if err := os.MkdirAll(root, 0700); err != nil { // #nosec G703 -- production uses a fixed /tmp UID namespace; tests supply their private temp namespace.
		return nil, 0, err
	}
	info, err := os.Lstat(root) // #nosec G703 -- inspect the same fixed UID namespace without following symlinks.
	if err != nil {
		return nil, 0, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || !ownedByUser(info) {
		return nil, 0, errors.New("unsafe CPU slot directory")
	}
	lock, err := openNamespaceFile(filepath.Join(root, protocolLock))
	if err != nil {
		return nil, 0, err
	}
	file, slot, err := admitOnce(root, lock, configured, effective)
	if err != nil || file != nil {
		closeErr := lock.Close()
		if err != nil {
			if file != nil {
				err = errors.Join(err, clearSlot(file))
			}
			return nil, 0, errors.Join(err, closeErr)
		}
		if closeErr != nil {
			return nil, 0, errors.Join(closeErr, clearSlot(file))
		}
		if err := publish(file); err != nil {
			return nil, 0, errors.Join(err, clearSlot(file))
		}
		return file, slot, nil
	}

	// Every slot is held. Name the holders, then block in the kernel on all slots at
	// once; a grant nobody keeps is closed, which releases that slot again for the
	// next waiter. No timer or retry loop runs while the wait is queued.
	files, err := openSlots(root, effective)
	if err != nil {
		return nil, 0, errors.Join(err, lock.Close())
	}
	log.Printf("==> CPU slots busy: all %d held; waiting, without polling, for the first to free:", effective)
	for _, line := range holderReport(root, effective) {
		log.Print("==>   " + line)
	}
	type grant struct {
		slot int
		err  error
	}
	grants := make(chan grant, effective)
	for slot, slotFile := range files {
		go func(slot int, slotFile *os.File) { grants <- grant{slot, waitLock(slotFile)} }(slot, slotFile)
	}
	discard := func(n int) {
		for ; n > 0; n-- {
			g := <-grants
			if err := files[g.slot].Close(); err != nil {
				log.Print("CPU slot close:", err)
			}
		}
	}
	var held *os.File
	select {
	case sig := <-signals:
		go discard(effective)
		return nil, 0, errors.Join(&waitInterrupted{sig}, lock.Close())
	case g := <-grants:
		slot, held = g.slot, files[g.slot]
		go discard(effective - 1)
		if g.err != nil {
			// The wait failed, so this copy holds no lock: close without truncating,
			// which would erase the real holder's record.
			return nil, 0, errors.Join(g.err, lock.Close(), held.Close())
		}
	}

	// Rule R3: the slot was granted outside the lock, so recheck the stamp under
	// protocol.lock. Block on that lock the same way, still selecting on signals.
	locked := make(chan error, 1)
	go func() { locked <- waitLock(lock) }()
	select {
	case sig := <-signals:
		// Do not close protocol.lock here: closing a descriptor another goroutine
		// is blocked in flock(2) on can itself block until the lock is free. Hand
		// the release to that goroutine instead.
		go func() {
			if err := <-locked; err != nil {
				log.Print("CPU slot lock:", err)
			} else if err := unlock(lock); err != nil {
				log.Print("CPU slot unlock:", err)
			}
			if err := lock.Close(); err != nil {
				log.Print("CPU slot close:", err)
			}
		}()
		return nil, 0, errors.Join(&waitInterrupted{sig}, clearSlot(held))
	case lockErr := <-locked:
		if lockErr != nil {
			return nil, 0, errors.Join(lockErr, lock.Close(), clearSlot(held))
		}
	}
	if err := confirmStamp(root, configured, slot); err != nil {
		return nil, 0, errors.Join(err, unlock(lock), lock.Close(), clearSlot(held))
	}
	if err := errors.Join(unlock(lock), lock.Close()); err != nil {
		return nil, 0, errors.Join(err, clearSlot(held))
	}
	if err := publish(held); err != nil {
		return nil, 0, errors.Join(err, clearSlot(held))
	}
	return held, slot, nil
}

// openSlots opens every slot file 0..effective-1 without locking it.
func openSlots(root string, effective int) ([]*os.File, error) {
	files := make([]*os.File, 0, effective)
	for slot := 0; slot < effective; slot++ {
		file, err := openNamespaceFile(filepath.Join(root, strconv.Itoa(slot)))
		if err != nil {
			return nil, errors.Join(err, closeFiles(files))
		}
		files = append(files, file)
	}
	return files, nil
}

func closeFiles(files []*os.File) error {
	var errs []error
	for _, file := range files {
		errs = append(errs, file.Close())
	}
	return errors.Join(errs...)
}

// clearSlot truncates the holder record and closes the descriptor, releasing the
// kernel lock. Every path that gives a slot up goes through here.
func clearSlot(file *os.File) error {
	return errors.Join(file.Truncate(0), file.Close())
}

// release clears and closes a held slot, logging any failure.
func release(file *os.File) {
	if err := clearSlot(file); err != nil {
		log.Print("CPU slot release:", err)
	}
}

// holderRecord is the one-line record a holder writes into its slot file. The
// working directory is last because it may contain spaces.
func holderRecord(pid int, since time.Time, cwd string) string {
	// timefmt-format-allow: shared slot-record wire format read by every participating repository's waiters and shown to people; never lexically compared
	return fmt.Sprintf("pid=%d since=%s cwd=%s\n", pid, since.UTC().Format(time.RFC3339), cwd)
}

// publish names this process as the slot's holder for waiters to report. The inode
// is rewritten in place, never replaced.
func publish(file *os.File) error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "unknown"
	}
	record := holderRecord(os.Getpid(), time.Now(), cwd)
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err = file.WriteAt([]byte(record), 0)
	return err
}

// readSlot reads a slot file through the same checks that guard locking it.
func readSlot(path string) ([]byte, error) {
	file, err := openNamespaceFile(path)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(file)
	return data, errors.Join(err, file.Close())
}

// parseHolderRecord reads the reference record format. cwd is last because it may
// contain spaces, so the fixed fields are cut off before cwd.
func parseHolderRecord(data []byte) (pid int, since, cwd string, ok bool) {
	record := strings.TrimSuffix(string(data), "\n")
	head, rest, found := strings.Cut(record, " cwd=")
	if _, err := fmt.Sscanf(head, "pid=%d since=%s", &pid, &since); err != nil || !found || pid <= 0 {
		return 0, "", "", false
	}
	return pid, since, rest, true
}

// holderReport describes each slot's holder from its published record. It is read
// while the slot is held by someone else, so a record can be absent (the holder does
// not publish, or is mid-write) or left by a holder that died.
func holderReport(root string, effective int) []string {
	lines := make([]string, 0, effective)
	for slot := 0; slot < effective; slot++ {
		prefix := fmt.Sprintf("slot %d/%d: ", slot+1, effective)
		data, err := readSlot(filepath.Join(root, strconv.Itoa(slot)))
		if err != nil {
			lines = append(lines, prefix+"holder unreadable: "+err.Error())
			continue
		}
		pid, since, cwd, ok := parseHolderRecord(data)
		if !ok {
			lines = append(lines, prefix+"held; the holder did not publish a record (an older helper copy, or it is just starting)")
			continue
		}
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			lines = append(lines, fmt.Sprintf("%sheld; stale record names exited pid %d (%s), so the holder is unidentified", prefix, pid, cwd))
			continue
		}
		lines = append(lines, fmt.Sprintf("%sheld by pid %d since %s in %s", prefix, pid, since, cwd))
	}
	return lines
}

// admitOnce makes one admission attempt under protocol.lock. No file and no error
// means no slot was free; acquire then blocks on the slots instead of retrying.
func admitOnce(root string, lock *os.File, configured, effective int) (*os.File, int, error) {
	admissionAttempts.Add(1)
	if ok, err := tryLock(lock); err != nil || !ok {
		return nil, 0, err
	}
	file, slot, err := takeSlot(root, configured, effective)
	if unlockErr := unlock(lock); unlockErr != nil {
		err = errors.Join(err, unlockErr)
		if file != nil {
			err, file = errors.Join(err, file.Close()), nil
		}
	}
	return file, slot, err
}

func takeSlot(root string, configured, effective int) (*os.File, int, error) {
	if err := confirmStamp(root, configured, -1); err != nil {
		return nil, 0, err
	}
	for slot := 0; slot < effective; slot++ {
		file, err := openNamespaceFile(filepath.Join(root, strconv.Itoa(slot)))
		if err != nil {
			return nil, 0, err
		}
		ok, err := tryLock(file)
		if err != nil {
			return nil, 0, errors.Join(err, file.Close())
		}
		if ok {
			return file, slot, nil
		}
		if err := file.Close(); err != nil {
			return nil, 0, err
		}
	}
	return nil, 0, nil
}

// confirmStamp applies the stamp rule while protocol.lock is held. own is the slot
// this copy already holds after a grant outside the lock (rule R3), or -1 before it
// takes one (rule R2). With no other slot held the stamp is rewritten to the
// configured count; otherwise an unreadable or different stamp refuses the check.
func confirmStamp(root string, configured, own int) error {
	stamp, state, err := readStamp(root)
	if err != nil {
		return err
	}
	held, err := otherSlotHeld(root, own)
	switch {
	case err != nil:
		return err
	case !held:
		if state == stampValid && stamp == configured {
			return nil
		}
		return writeStamp(root, stampContent(strconv.Itoa(configured)))
	case state == stampMalformed:
		return &refusal{fmt.Sprintf(malformedFormat, root)}
	case stamp != configured:
		return &refusal{fmt.Sprintf(mismatchFormat, strconv.Itoa(stamp), strconv.Itoa(configured))}
	}
	return nil
}

// otherSlotHeld probes every canonical slot file in the namespace except own, so the
// answer does not depend on the stamp's range or on the stamp surviving.
func otherSlotHeld(root string, own int) (bool, error) {
	entries, err := os.ReadDir(root) // #nosec G703 -- the same fixed UID namespace acquire validated.
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		slot, ok := slotIndex(entry.Name())
		if !ok || slot == own {
			continue
		}
		file, err := openNamespaceFile(filepath.Join(root, entry.Name()))
		if err != nil {
			return false, err
		}
		free, err := tryLock(file)
		// Closing the probe's descriptor releases its lock at once.
		if err = errors.Join(err, file.Close()); err != nil {
			return false, err
		}
		if !free {
			return true, nil
		}
	}
	return false, nil
}

type waitInterrupted struct{ signal os.Signal }

func (e *waitInterrupted) Error() string { return "interrupted waiting for CPU slot" }

func supervise(args []string, env []string, signals <-chan os.Signal) int {
	cmd := exec.Command(args[0], args[1:]...) // #nosec G702 -- this CLI deliberately executes its caller-provided argv directly, without a shell or privilege change.
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		log.Print(err)
		return 2
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig := <-signals:
			if s, ok := sig.(syscall.Signal); ok {
				if err := syscall.Kill(-cmd.Process.Pid, s); err != nil && !errors.Is(err, syscall.ESRCH) {
					log.Print(err)
				}
			}
		case err := <-done:
			if err == nil {
				return 0
			}
			if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return 128 + int(status.Signal())
			}
			if cmd.ProcessState.ExitCode() >= 0 {
				return cmd.ProcessState.ExitCode()
			}
			return 2
		}
	}
}

func run(args []string) int {
	return runAt(args, fmt.Sprintf(namespaceFormat, strconv.Itoa(os.Getuid())))
}

func runAt(args []string, root string) int {
	if len(args) == 0 {
		log.Print("usage: run COMMAND [ARG ...]")
		return 2
	}
	cpus, err := strconv.Atoi(os.Getenv("WEFT_CHECK_CPU_COUNT"))
	if err != nil || cpus < 1 {
		log.Print("CPU limiter: invalid CPU count")
		return 2
	}
	configured := defaultSlots
	if raw := os.Getenv("WEFT_CHECK_CPU_SLOTS_CONFIGURED"); raw != "" {
		var ok bool
		if configured, ok = canonicalCount(raw); !ok {
			log.Print(invalidSlots)
			return 2
		}
	}
	callerGOMAXPROCS := 0
	if raw := os.Getenv("WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS"); raw != "" {
		if callerGOMAXPROCS, err = strconv.Atoi(raw); err != nil || callerGOMAXPROCS < 1 {
			log.Print("CPU limiter: invalid GOMAXPROCS")
			return 2
		}
	}
	kept, callerP, err := parseFlags(os.Getenv("WEFT_CHECK_CPU_ORIGINAL_GOFLAGS"))
	if err != nil {
		log.Print("CPU limiter:", err)
		return 2
	}
	effective, budget := slotsAndBudget(cpus, configured, callerGOMAXPROCS, callerP)
	flags, err := renderFlags(kept, budget)
	if err != nil {
		log.Print("CPU limiter:", err)
		return 2
	}
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	// A fixed machine-local namespace, independent of repo and terminal TMPDIR.
	file, slot, err := acquire(root, configured, effective, signals)
	var interrupted *waitInterrupted
	var refused *refusal
	switch {
	case errors.As(err, &interrupted):
		if sig, ok := interrupted.signal.(syscall.Signal); ok {
			return 128 + int(sig)
		}
		return 130
	case errors.As(err, &refused):
		log.Print(refused.message)
		return 2
	case err != nil:
		log.Print("CPU limiter:", err)
		return 2
	}
	defer release(file)
	env := os.Environ()
	for _, key := range []string{"GOFLAGS", "GOMAXPROCS", "WEFT_CHECK_CPU_ACTIVE", "WEFT_CHECK_CPU_ORIGINAL_GOFLAGS",
		"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS", "WEFT_CHECK_CPU_COUNT", "WEFT_CHECK_CPU_SLOTS_CONFIGURED"} {
		for i := len(env) - 1; i >= 0; i-- {
			if strings.HasPrefix(env[i], key+"=") {
				env = append(env[:i], env[i+1:]...)
			}
		}
	}
	env = append(env, "GOFLAGS="+flags, fmt.Sprintf("GOMAXPROCS=%d", budget), "WEFT_CHECK_CPU_ACTIVE=1")
	log.Printf("==> CPU slot %d/%d: GOMAXPROCS=%d Go -p=%d", slot+1, effective, budget, budget)
	// GNU Make command-line variables in MAKEFLAGS override environment values.
	// Reassert only the scheduling variables; preserve every scope/workflow override.
	if name := filepath.Base(args[0]); name == "make" || name == "gmake" {
		args = append(append([]string{}, args...), fmt.Sprintf("GOMAXPROCS=%d", budget), "GOFLAGS="+strings.ReplaceAll(flags, "$", "$$"))
	}
	return supervise(args, env, signals)
}

type docRow struct{ CPUs, Slots, Budget int }

// docFacts is everything the CONTRIBUTING.md region states, taken from this helper.
type docFacts struct {
	Variable, Namespace, Stamp, Mismatch, Malformed string
	Default                                         int
	Rows                                            []docRow
}

func currentDocFacts() docFacts {
	namespace := fmt.Sprintf(namespaceFormat, "<uid>")
	facts := docFacts{
		Variable:  slotsVariable,
		Namespace: namespace,
		Stamp:     strings.TrimSuffix(stampContent("<N>"), "\n"),
		Mismatch:  fmt.Sprintf(mismatchFormat, "<stamp>", "<N>"),
		Malformed: fmt.Sprintf(malformedFormat, namespace),
		Default:   defaultSlots,
	}
	for _, cpus := range []int{8, 10, 16} {
		slots, budget := slotsAndBudget(cpus, defaultSlots, 0, 0)
		facts.Rows = append(facts.Rows, docRow{cpus, slots, budget})
	}
	return facts
}

func renderDocRegion(f docFacts) (string, error) {
	for _, value := range []string{f.Variable, f.Namespace, f.Stamp, f.Mismatch, f.Malformed} {
		if value == "" {
			return "", errors.New("documentation value is empty")
		}
	}
	if f.Default < 1 || len(f.Rows) == 0 {
		return "", errors.New("documentation defaults are empty")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "`%s` sets the slot count (default %d). It must be a positive integer without\n", f.Variable, f.Default)
	b.WriteString("leading zeros; any other value exits 2 on every path, including CI, opt-out and nested runs.\n")
	fmt.Fprintf(&b, "Slots live under `%s`, whose `slots` file records the count the running\n", f.Namespace)
	fmt.Fprintf(&b, "checks use as `%s`. Per-slot limits at the default count:\n\n", f.Stamp)
	b.WriteString("| Logical CPUs | Slots | `GOMAXPROCS` and `-p` per slot |\n| --- | --- | --- |\n")
	for _, row := range f.Rows {
		if row.CPUs < 1 || row.Slots < 1 || row.Budget < 1 {
			return "", fmt.Errorf("documentation row %+v is empty", row)
		}
		fmt.Fprintf(&b, "| %d | %d | %d |\n", row.CPUs, row.Slots, row.Budget)
	}
	fmt.Fprintf(&b, "\nA check configured for a different count than the checks holding slots is refused:\n`%s`\n", f.Mismatch)
	fmt.Fprintf(&b, "\nWhile a check holds a slot, an unreadable stamp is refused:\n`%s`\n", f.Malformed)
	return b.String(), nil
}

func docRegion() (string, error) { return renderDocRegion(currentDocFacts()) }

// entry prints the documentation region only when -doc-region is the sole argument,
// so no supervised command line reaches it.
func entry(args []string, stdout io.Writer) int {
	if len(args) != 1 || args[0] != docRegionFlag {
		return run(args)
	}
	region, err := docRegion()
	if err == nil {
		_, err = io.WriteString(stdout, region)
	}
	if err != nil {
		log.Print("CPU limiter: ", err)
		return 1
	}
	return 0
}

func main() { log.SetFlags(0); os.Exit(entry(os.Args[1:], os.Stdout)) }
