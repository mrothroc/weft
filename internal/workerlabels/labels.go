// Package workerlabels owns the host-side worker taxonomy vocabulary that
// used to leak into core as a typed WorkerShape field. Core carries worker
// class/shape opaquely inside the Labels map (WorkerIdentity.Labels on the
// wire, WorkerInfo.Labels on the MCP view) and never reasons about it; this
// package defines the reserved label keys/values and the single predicate
// that derives a self-managed worker's shape from its project_root.
//
// The key/value strings here are a cross-repo contract (see the worker
// CLI/MCP design, §9 "Boundary: worker taxonomy moves to Labels"): the cloud
// daemon plugin mirrors the identical strings for its own workers. Keep
// them defined in exactly one place per repo so a change is a single lockstep
// edit.
package workerlabels

import (
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/worker"
)

// Reserved worker-taxonomy label keys carried in the Labels map.
const (
	// LabelClass distinguishes who manages the worker: self-hosted
	// (self-managed daemon on a machine the operator owns) vs cloud
	// (platform-managed). Values: ClassSelfHosted, ClassCloud.
	LabelClass = "class"

	// LabelShape classifies the worker's workspace lifecycle. Values:
	// ShapePersistentProject, ShapeEphemeralSandbox.
	LabelShape = "shape"

	// LabelHost carries the real hostname of the machine the worker runs on,
	// self-reported at registration. It is what lets the fleet view tell
	// `local` (this host) apart from `remote` (another self-managed host);
	// without it two self-managed workers on different machines are
	// indistinguishable. The value is derived from os.Hostname (see Hostname),
	// never a constant.
	LabelHost = "host"

	// LabelMode carries how the worker process was launched: foreground
	// (attached tty) or headless (detached). Values: ModeForeground,
	// ModeHeadless. `cloud` (platform-managed) workers leave it unset.
	LabelMode = "mode"
)

// Worker launch-mode values carried in LabelMode.
//
// These string literals are an INTENTIONAL independent-but-aligned contract
// with internal/worker/runtimeregistry.Mode: both spell the launch mode the
// same way, but this package deliberately does NOT import runtimeregistry so
// the wire-label vocabulary stays free of the on-disk-registry package. Keep
// the two literal sets in lockstep by value.
const (
	// ModeForeground is an attached worker (tty; streams output; Ctrl-C stops
	// it). It is also the default launch mode (see NormalizeMode).
	ModeForeground = "foreground"

	// ModeHeadless is a detached/daemonized worker (survives terminal close;
	// output goes to a log sink).
	ModeHeadless = "headless"
)

// hostnameFn is the seam through which Hostname reads the OS hostname. It is a
// package var (defaulting to os.Hostname) so tests can inject distinct
// hostnames to exercise the local-vs-remote host distinction; production
// always derives the real hostname.
var hostnameFn = os.Hostname

// Hostname returns the real hostname of the machine, derived from os.Hostname
// (via the hostnameFn seam). If the OS call errors or yields an empty string,
// it returns the sentinel "unknown" so the host label is always present and
// non-empty — this is an error sentinel, NOT a fabricated hostname.
func Hostname() string {
	name, err := hostnameFn()
	if err != nil || name == "" {
		return "unknown"
	}
	return name
}

// NormalizeMode returns mode unchanged when it is exactly ModeForeground or
// ModeHeadless; any other value (empty or malformed) defaults to
// ModeForeground, matching the launch convention that headless requires an
// explicit opt-in. This guards the wire against an out-of-contract mode value.
func NormalizeMode(mode string) string {
	switch mode {
	case ModeForeground, ModeHeadless:
		return mode
	default:
		return ModeForeground
	}
}

// Worker class values.
const (
	// ClassSelfHosted marks a worker running on a machine the operator
	// manages directly (local or remote self-hosted daemon).
	ClassSelfHosted = "self-hosted"

	// ClassCloud marks a platform-managed worker. Emitted by the cloud
	// plugin, never by the host for a local worker; defined here so the
	// vocabulary lives in one place.
	ClassCloud = "cloud"
)

// Worker shape values.
const (
	// ShapePersistentProject identifies a Git-backed source checkout. Worker
	// policy selects managed per-lease worktrees or dedicated project-root execution.
	ShapePersistentProject = "persistent_project"

	// ShapeEphemeralSandbox provisions a fresh workspace per lease and tears
	// it down on release (a worker with no usable persistent worktree).
	ShapeEphemeralSandbox = "ephemeral_sandbox"
)

// DeriveShape returns ShapePersistentProject iff the labels advertise a
// project_root that points at an existing directory containing a `.git`
// entry; any other shape — missing key, empty value, dangling path, or
// non-git directory (and a nil map) — yields ShapeEphemeralSandbox. The
// predicate is cheap and side-effect free: it inspects the filesystem via
// os.Stat only and never mutates it.
//
// This is the sole label->shape interpretation on the host; core carries the
// labels but never runs this.
func DeriveShape(labels map[string]string) string {
	if labels == nil {
		return ShapeEphemeralSandbox
	}
	root, ok := labels[worker.ProjectRootLabel]
	if !ok || root == "" {
		return ShapeEphemeralSandbox
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return ShapeEphemeralSandbox
	}
	// `.git` can be a directory (regular repo) or a file (worktree pointer);
	// either way os.Stat returns a nil error when it exists.
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return ShapeEphemeralSandbox
	}
	return ShapePersistentProject
}

// SelfHostedLabels returns the taxonomy labels for a self-managed worker
// rooted at projectRoot: class=self-hosted, shape derived from the root, and
// the project_root label itself. The project_root key is always set (even
// when empty) so downstream dispatch routing that reads it keeps its existing
// behavior. Callers may add further routing labels (region, gpu, ...) to the
// returned map.
func SelfHostedLabels(projectRoot string) map[string]string {
	labels := map[string]string{
		worker.ProjectRootLabel: projectRoot,
	}
	labels[LabelClass] = ClassSelfHosted
	labels[LabelShape] = DeriveShape(labels)
	return labels
}

// SelfHostedRegistrationLabels returns the full label set a self-managed worker
// advertises at REGISTRATION: the class+shape+project_root from
// SelfHostedLabels, plus the self-reported host (LabelHost, from Hostname) and
// launch mode (LabelMode, normalized via NormalizeMode). mode is the launch
// mode observed/selected by the caller (foreground|headless).
//
// SelfHostedLabels itself is deliberately left unchanged: its callers on the
// roster / lister / shape read-back paths have no launch mode and must keep the
// exact prior map. Host+mode are additive keys layered on only at registration.
func SelfHostedRegistrationLabels(projectRoot, mode string) map[string]string {
	labels := SelfHostedLabels(projectRoot)
	labels[LabelHost] = Hostname()
	labels[LabelMode] = NormalizeMode(mode)
	return labels
}
