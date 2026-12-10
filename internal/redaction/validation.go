package redaction

import (
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const MaxSecretBytes = 32 << 10
const MaxInventoryBytes = 1 << 20
const ShortSecretDiagnostic = "INVALID_PARAMS: unsafe_secret (too_short): configured secrets must contain at least 8 bytes. Unset an unused secret or replace it with a supported provider-issued value; do not pad it."

// UnsafeSecretError carries only a fixed policy reason, never a value or cause.
type UnsafeSecretError struct{ Reason string }

func (e *UnsafeSecretError) Error() string {
	if e.Reason == "too_short" {
		return ShortSecretDiagnostic
	}
	if e.Reason == "inventory_limit" {
		return "INVALID_PARAMS: unsafe_secret (inventory_limit): restart the worker before admitting more credential versions; retained credentials cannot be discarded."
	}
	return "INVALID_PARAMS: unsafe_secret (" + e.Reason + "): unset the conflicting value or use a supported provider-issued credential."
}
func (*UnsafeSecretError) ErrorKind() string { return "unsafe_secret" }

const LegacyLogDiagnostic = "Refusing unmarked worker logs. Use --allow-legacy to read them with best-effort redaction; old files may contain secrets."
const LegacyLogWarning = "WARNING: legacy worker logs are redacted at read time using currently configured secrets; fragments or unknown old secrets may remain. Existing files are unchanged."

const CrashSectionHeading = "--- crash output (redacted at capture) ---"

var renderingAtoms = []string{"allow_legacy", "warnings", "WORKER_ID", (&UnsafeSecretError{Reason: "too_large"}).Error(), (&UnsafeSecretError{Reason: "reserved"}).Error(), (&UnsafeSecretError{Reason: "inventory_limit"}).Error(), "generation=", DiagnosticUnavailable, "REFUSED_ADMISSION", LegacyLogDiagnostic, LegacyLogWarning, "CAPTURE_FILE_IDENTITY_UNAVAILABLE", "LEGACY_WORKER_LOG", "evidence_schema", "generation", "ordinary", "identity", "BirthSeconds", "BirthNanos", CrashSectionHeading, "no_complete_crash_receipt", "eof_synced", "clean_close", "ordinary_deadline", "fatal_write_deadline", "crash_deadline", "io_failure", "collector_unavailable", "capture_failure", "capture_capacity", "managed_frame_invalid", "ADD_SECRET", "CAPTURE_FAILED", "Crash capture unavailable (lost: no completion receipt).", Marker, "stdout", "stderr", "slog", "engine.stdout", "engine.stderr", "plugin", "crash", "diagnostic", "unknown", "[stdout]", "[stderr]", "[slog]", "[engine.stdout]", "[engine.stderr]", "[plugin]", "[crash]", "[diagnostic]", "# weft-worker-log-v2", "# weft-worker-crash-v2", "foreground", "headless", "schema_version", "worker_id", "started_at", "project_root", "log_path", "last_lease_loss", ShortSecretDiagnostic, GeneratedOutputDiagnostic, "execution_id", "lease_id", "lease_generation", "observed_at", "cleanup_state", "confirmed", "unconfirmed", "READY 1\n", "READY 2\n", "unsafe_generated_output", "literal_collision", "generated_identity", "COLLECTOR_STARTING", "PREPARED", "CANCELLED", "COMMIT", "SHUTDOWN_ACCEPTED", "SHUTDOWN_DONE"}

// ValidateSecret refuses short credentials before publication to the worker
// inventory. New's token-only matching is a backstop for explicit literals.
func ValidateSecret(value string) error {
	reason := ""
	switch {
	case len(value) < MinEnvValueLen:
		reason = "too_short"
	case len(value) > MaxSecretBytes:
		reason = "too_large"
	default:
		for _, atom := range reservedRenderingAtoms {
			if strings.Contains(atom, value) {
				reason = "reserved"
				break
			}
		}
		for _, atom := range []string{Marker, " |"} {
			if strings.Contains(value, atom) {
				reason = "reserved"
			}
			for n := 1; n < len(atom) && n < len(value); n++ {
				if strings.HasPrefix(value, atom[len(atom)-n:]) || strings.HasSuffix(value, atom[:n]) {
					reason = "reserved"
				}
			}
		}
	}
	if reason != "" {
		return &UnsafeSecretError{Reason: reason}
	}
	return nil
}

// Inventory is the admitted union retained for late diagnostics. Publication must
// follow Admit; callers never destructively sanitize with separate inventories.
type Inventory struct {
	mu              sync.RWMutex
	values          []string
	bytes           int
	fragmentBytes   int64
	matcher         *Matcher
	generated       []string
	generatedScopes map[string][]string
	generatedBytes  int
	seen            map[string]bool
}

func (i *Inventory) Admit(values ...string) error { return i.admit(nil, values...) }

// AdmitForGenerated atomically admits credentials and reserves the one startup
// name inventory. Later refresh/registration admissions check the same plan.
// The Q4 fixed-label containment rule also applies to these dynamic labels;
// marker/fence overlap rules remain in ValidateSecret.
func (i *Inventory) AdmitForGenerated(generated []string, values ...string) error {
	return i.admit(generated, values...)
}
func (i *Inventory) admit(generated []string, values ...string) error {
	for _, v := range values {
		if err := ValidateSecret(v); err != nil {
			return err
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	pending := make([]string, 0, len(values))
	size := i.bytes
	fragmentBytes := i.fragmentBytes
	if i.seen == nil {
		i.seen = map[string]bool{}
	}
	pendingSet := map[string]bool{}
	for _, v := range values {
		if !i.seen[v] && !pendingSet[v] {
			pending = append(pending, v)
			pendingSet[v] = true
			if len(v) > MaxInventoryBytes-size {
				return &UnsafeSecretError{Reason: "inventory_limit"}
			}
			size += len(v)
			fragmentBytes += SharedFragmentBytes(len(v))
		}
	}
	// Charge prefix tables, both fragment index epochs and transient maps/slices before
	// constructing a matcher. The other half remains for capture/metadata state.
	if int64(size)*24+int64(len(i.values)+len(pending))*256+2*fragmentBytes > 32<<20 {
		return &UnsafeSecretError{Reason: "inventory_limit"}
	}
	if len(pending) == 0 && len(generated) == 0 {
		return nil
	}
	// Validate before changing either inventory, including when values were
	// admitted earlier by CLI initialization. A failed worker-scope admission
	// never authorizes any generated output.
	generatedBytes := i.generatedBytes
	for _, v := range generated {
		generatedBytes += len(v) + 16
	}
	if generatedBytes > 32<<20 {
		return &UnsafeSecretError{Reason: "inventory_limit"}
	}
	all := append(append([]string(nil), i.values...), pending...)
	matcher := New(all...)
	planned := append(append([]string(nil), i.generated...), generated...)
	for _, scope := range i.generatedScopes {
		planned = append(planned, scope...)
	}
	if err := ValidateGenerated(matcher, planned...); err != nil {
		return &UnsafeSecretError{Reason: "generated_identity"}
	}
	matcher.reuseFragmentKeys(i.matcher, pending)
	if i == &Issued && len(pending) != 0 {
		if barrier := currentAdmissionBarrier.Load(); barrier != nil {
			if err := barrier.register(pending); err != nil {
				return err
			}
		}
	}
	if len(generated) != 0 {
		i.generated = append(i.generated, generated...)
		i.generatedBytes = generatedBytes
	}
	if len(pending) == 0 {
		return nil
	}
	for _, v := range pending {
		i.seen[v] = true
	}
	i.values = append(i.values, pending...)
	i.bytes = size
	i.fragmentBytes = fragmentBytes
	i.matcher = matcher
	return nil
}

// ReplaceGeneratedScope atomically replaces one owner's live generated manifest.
// It never discards startup pins or credential versions. Owners retire values
// only after the corresponding artifact has been pruned and cannot be re-emitted.
func (i *Inventory) ReplaceGeneratedScope(owner string, generated []string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	cost := func(values []string) int {
		if len(values) == 0 {
			return 0
		}
		size := len(owner) + 64
		for _, value := range values {
			size += len(value) + 16
		}
		return size
	}
	size := i.generatedBytes - cost(i.generatedScopes[owner]) + cost(generated)
	if size > 32<<20 {
		return &UnsafeSecretError{Reason: "inventory_limit"}
	}
	if err := ValidateGenerated(i.matcher, generated...); err != nil {
		return &UnsafeSecretError{Reason: "generated_identity"}
	}
	if i.generatedScopes == nil {
		i.generatedScopes = map[string][]string{}
	}
	if len(generated) == 0 {
		delete(i.generatedScopes, owner)
	} else {
		i.generatedScopes[owner] = append([]string(nil), generated...)
	}
	i.generatedBytes = size
	return nil
}

func (i *Inventory) Matcher() *Matcher { i.mu.RLock(); defer i.mu.RUnlock(); return i.matcher }
func (i *Inventory) Values() []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return append([]string(nil), i.values...)
}

// Issued retains host-issued credentials/references through process exit.
var Issued Inventory

func Environment(env []string, extra ...string) (*Matcher, error) {
	values := append(EnvValues(env), extra...)
	if err := Issued.Admit(values...); err != nil {
		return nil, err
	}
	return Issued.Matcher(), nil
}

// Admission ACK is installed by active worker capture. It runs before the new
// inventory is published; it must not call back into Issued while admission owns
// its mutex. Only the collector's private ACK reader can complete this barrier.
type admissionBarrier struct{ register func([]string) error }

var currentAdmissionBarrier atomic.Pointer[admissionBarrier]

func InstallAdmissionBarrier(register func([]string) error) func() {
	barrier := &admissionBarrier{register: register}
	old := currentAdmissionBarrier.Swap(barrier)
	return func() { currentAdmissionBarrier.CompareAndSwap(barrier, old) }
}

func captureReceiptRenderingAtoms() []string {
	var atoms []string
	for _, state := range []string{"lost", "none", "complete"} {
		for _, reason := range []string{"no_complete_crash_receipt", "eof_synced", "clean_close", "ordinary_deadline", "fatal_write_deadline", "crash_deadline", "io_failure", "collector_unavailable"} {
			prefix := `{"format":2,"crash":` + strconv.Quote(state) + `,"reason":` + strconv.Quote(reason)
			atoms = append(atoms, prefix+`}`)
			for _, failure := range []string{"managed_frame_invalid", "capture_capacity", "io_failure"} {
				atoms = append(atoms, prefix+`,"capture_failure":`+strconv.Quote(failure)+`}`)
			}
		}
	}
	return atoms
}

var reservedRenderingAtoms = func() []string {
	atoms := append(renderingAtoms, captureReceiptRenderingAtoms()...)
	for _, source := range []string{"stdout", "stderr", "slog", "engine.stdout", "engine.stderr", "plugin", "crash", "diagnostic"} {
		atoms = append(atoms, "\n["+source+"]")
	}
	return atoms
}()

// InstallCaptureAdmissionBarrier registers the initial inventory and attaches
// capture admission before any producer is exposed to the collector.
func InstallCaptureAdmissionBarrier(register func([]string) error) (func(), error) {
	Issued.mu.Lock()
	defer Issued.mu.Unlock()
	if err := register(append([]string(nil), Issued.values...)); err != nil {
		return nil, err
	}
	return InstallAdmissionBarrier(register), nil
}
