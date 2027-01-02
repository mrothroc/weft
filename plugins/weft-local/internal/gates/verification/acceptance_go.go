package verification

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	ac "wefthq.dev/weft/plugins/weft-local/internal/verification"
)

type acceptanceRun struct {
	input VerificationInput
	env   []string
}

func (r acceptanceRun) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.input.ResultRef == nil {
		return nil
	}
	ref := *r.input.ResultRef
	if r.input.CheckoutCommonDir != "" {
		ref.RepositoryCommonDir = r.input.CheckoutCommonDir
	}
	if err := checkBoundCheckout(ctx, r.input.Root, ref); err != nil {
		if executor.ProcessObservationFailure(err) != nil {
			return err
		}
		return &EnvironmentError{Kind: "acceptance_checkout", Item: "could not verify clean result head"}
	}
	state, err := baseGit(ctx, r.input.Root, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		if executor.ProcessObservationFailure(err) != nil {
			return err
		}
		return &EnvironmentError{Kind: "acceptance_checkout", Item: "could not verify workspace status"}
	}
	if state != "" {
		return errors.New("checkout changed")
	}
	return nil
}

func (r acceptanceRun) goCommand(ctx context.Context, tee io.Writer, args ...string) (string, error) {
	if err := r.check(ctx); err != nil {
		return "", err
	}
	deadline, _ := ctx.Deadline()
	left := time.Until(deadline)
	if left <= 0 {
		return "", context.DeadlineExceeded
	}
	if args[0] == "test" {
		args = slices.Insert(args, 1, "-timeout="+goTestPerBinaryTimeout(left).String())
	}
	res := runChecked(ctx, execproc.Spec{Binary: "go", Args: args, Dir: r.input.Root, Env: r.env, ReplaceEnv: true, Timeout: left, WaitDelay: execproc.CLIWaitDelay, StdoutTee: tee})
	if executor.ProcessObservationFailure(res.Err) != nil {
		return "", res.Err
	}
	if !drained(ctx) {
		return "", errors.New("process drain unconfirmed")
	}
	if res.Class == execproc.StartError || res.Class == execproc.Timeout || cacheMiss(res) {
		return "", &EnvironmentError{Kind: "acceptance_prerequisite", Item: "check the Go toolchain, module cache and test budget"}
	}
	if res.Class != execproc.Success || res.ExitCode != 0 || res.Err != nil {
		return "", fmt.Errorf("go %s failed (exit %d)", args[0], res.ExitCode)
	}
	if tee == nil && res.StdoutTruncated {
		return "", errors.New("package list truncated")
	}
	return res.Stdout, nil
}

// Check workspace declarations before even go list can follow a local replacement.
func acceptanceModules(root string) (string, []string, error) {
	work := "off"
	dirs := []string{"."}
	invalid := &EnvironmentError{Kind: "acceptance_prerequisite", Item: "requires local Go modules and replacements"}
	local := func(dir string) bool {
		if !filepath.IsLocal(dir) {
			return false
		}
		target := filepath.Join(root, dir)
		real, err := filepath.EvalSymlinks(target)
		return err == nil && real == target
	}
	replacements := func(dir string, rs []*modfile.Replace) bool {
		for _, r := range rs {
			if r.New.Version == "" && (filepath.IsAbs(r.New.Path) || !local(filepath.Join(dir, r.New.Path))) {
				return false
			}
		}
		return true
	}
	if data, err := readPolicyFile(root, "go.work"); err == nil && data != nil {
		parsed, err := modfile.ParseWork("go.work", data, nil)
		if err != nil || !replacements(".", parsed.Replace) {
			return "", nil, invalid
		}
		work = filepath.Join(root, "go.work")
		dirs = nil
		for _, use := range parsed.Use {
			dirs = append(dirs, filepath.Clean(use.Path))
		}
	} else if err != nil {
		return "", nil, invalid
	}
	if len(dirs) == 0 {
		return "", nil, invalid
	}
	var scopes []string
	for _, dir := range dirs {
		if !local(dir) {
			return "", nil, invalid
		}
		data, err := readPolicyFile(root, filepath.Join(dir, "go.mod"))
		if err != nil || data == nil {
			return "", nil, invalid
		}
		m, err := modfile.Parse("go.mod", data, nil)
		if err != nil || !replacements(dir, m.Replace) {
			return "", nil, invalid
		}
		scopes = append(scopes, packageArg(filepath.ToSlash(filepath.Join(dir, "..."))))
	}
	return work, scopes, nil
}

type acceptanceInvocation struct {
	ac.GoCheck
	events  acceptanceEvents
	targets []string
}

func (r acceptanceRun) resolve(ctx context.Context, c ac.GoCheck) (acceptanceInvocation, error) {
	inv := acceptanceInvocation{GoCheck: c, events: acceptanceEvents{packages: map[string]*packageEvents{}, names: map[string]bool{}}}
	if c.Filter != "" && !slices.Contains(inv.Names, c.Filter) {
		inv.Names = append(inv.Names, c.Filter)
	}
	for _, name := range inv.Names {
		inv.events.names[name] = false
	}
	mods := newSelectionModules(r.input.Root)
	for _, selector := range c.Packages {
		base := strings.TrimSuffix(strings.TrimPrefix(selector, "./"), "...")
		if base == "" {
			base = "."
		}
		if owner, err := mods.owner(filepath.Clean(base), false); err != nil || owner != "." {
			return inv, errors.New("package outside workspace")
		}
		out, err := r.goCommand(ctx, nil, "list", "-mod=readonly", "-f", "{{.ImportPath}}\t{{.Dir}}\t{{if or .TestGoFiles .XTestGoFiles}}tests{{else}}none{{end}}", selector)
		if err != nil {
			return inv, err
		}
		if out == "" {
			return inv, fmt.Errorf("no packages match %s", selector)
		}
		for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) != 3 {
				return inv, errors.New("invalid package list")
			}
			dir, err := filepath.Rel(r.input.Root, fields[1])
			if err != nil || !filepath.IsLocal(dir) {
				return inv, errors.New("outside package")
			}
			if owner, err := mods.owner(dir, false); err != nil || owner != "." {
				return inv, errors.New("invalid package directory")
			}
			if inv.events.packages[fields[0]] == nil {
				inv.events.packages[fields[0]] = &packageEvents{noTests: fields[2] == "none"}
				inv.targets = append(inv.targets, packageArg(filepath.ToSlash(dir)))
			}
		}
	}
	return inv, nil
}

// RunAcceptanceGo produces fresh evidence, with no base comparison or degraded approval.
func RunAcceptanceGo(ctx context.Context, input VerificationInput, plan ac.AcceptanceChecks) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	// Standalone callers can supply a logical project root (e.g. under
	// macOS /var). Compare module and package directories to its physical
	// path. Managed roots retain the exact identity admitted by the host.
	if input.ResultRef == nil {
		root, err := filepath.EvalSymlinks(input.Root)
		if err != nil {
			return "", &EnvironmentError{Kind: "acceptance_prerequisite", Item: "cannot resolve project root"}
		}
		input.Root = root
	}
	if err := input.prepareCache(ctx); err != nil {
		return "", err
	}
	work, scopes, err := acceptanceModules(input.Root)
	if err != nil {
		return "", err
	}
	env := nestedEnvironment(input.cache.Apply(declaredCommandEnvironment(input.Root), input.Root), input.Root)
	for i, s := range env {
		if strings.HasPrefix(s, "GOWORK=") {
			env[i] = "GOWORK=" + work
		}
	}
	r := acceptanceRun{input, env}
	var runs []acceptanceInvocation
	var selectorCount, packages int
	if len(plan.Go) == 0 {
		for _, name := range plan.Names {
			plan.Go = append(plan.Go, ac.GoCheck{Packages: scopes, Filter: name})
		}
	}
	if len(plan.Go) == 0 || plan.Invalid != "" {
		return "", errors.New("no valid Go checks")
	}
	if len(plan.Go) > 16 {
		return "", errors.New("too many Go requests")
	}
	for _, c := range plan.Go {
		selectorCount += len(c.Packages)
		if selectorCount > 32 {
			return "", errors.New("too many selectors")
		}
		inv, err := r.resolve(ctx, c)
		if err != nil {
			return "", err
		}
		packages += len(inv.targets)
		if packages > 512 {
			return "", errors.New("too many packages")
		}
		runs = append(runs, inv)
	}
	total := 0
	seen := map[string]bool{}
	for _, inv := range runs {
		args := []string{"test", "-json", "-count=1", "-p=1", "-parallel=1", "-mod=readonly"}
		if inv.Filter != "" {
			args = append(args, "-run=^"+inv.Filter+"$")
		}
		for _, name := range plan.Names {
			if !slices.Contains(inv.Names, name) {
				inv.events.names[name] = false
			}
		}
		_, err := r.goCommand(ctx, &inv.events, append(args, inv.targets...)...)
		if err != nil {
			if inv.events.reason != "" && executor.ProcessObservationFailure(err) == nil && drained(ctx) {
				return "", fmt.Errorf("%s: %w", inv.events.reason, err)
			}
			return "", err
		}
		if err := inv.events.outcome(inv.Names); err != nil {
			return "", err
		}
		total += inv.events.passed
		for name, passed := range inv.events.names {
			seen[name] = seen[name] || passed
		}
	}
	for _, name := range plan.Names {
		if !seen[name] {
			return "", fmt.Errorf("%s did not run", name)
		}
	}
	if err := r.check(ctx); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d Go tests passed across %d package runs", total, packages), nil
}
