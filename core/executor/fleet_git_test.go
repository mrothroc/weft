package executor

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/testutil/gitfixture"
)

const fleetGitSourceRef = "refs/heads/source"

func fleetGitTestBinding() RunBinding {
	return RunBinding{
		RunID: "fleet-run", Attempt: 2, Placement: "pool", DispatchedAt: time.Now().UTC(),
		Lease: LeaseRef{Token: "private-grant", Generation: "9"},
	}
}

func fleetGitTestDescriptor(baseOID string) FleetGitDescriptor {
	return FleetGitDescriptor{
		RepositoryID: "project", SourceEndpointID: "source", SourceRef: fleetGitSourceRef,
		BaseOID: baseOID, ResultEndpointID: "results",
		ResultRef: "refs/heads/weft/results/fleet-run/attempt-2-g9",
	}
}

func fleetGitFileURL(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

func TestFleetGitDescriptorValidation(t *testing.T) {
	for _, test := range []struct {
		name        string
		endpointID  string
		endpointURL string
		change      func(*FleetGitDescriptor)
	}{
		{name: "valid"},
		{name: "URL userinfo", endpointID: "source", endpointURL: "ssh://user:secret@source.example/repo"},
		{name: "URL username only", endpointID: "results", endpointURL: "ssh://user@results.example/repo"},
		{name: "bare username", endpointID: "results", endpointURL: "user@results.example:repo"},
		{name: "query", endpointID: "source", endpointURL: "ssh://source.example/repo?token=secret"},
		{name: "fragment", endpointID: "results", endpointURL: "ssh://results.example/repo#secret"},
		{name: "helper syntax", endpointID: "results", endpointURL: "ext::git-remote-custom repo"},
		{name: "endpoint ID is not a URL", change: func(d *FleetGitDescriptor) { d.SourceEndpointID = "ssh://source.example/repo" }},
		{name: "unknown endpoint ID", change: func(d *FleetGitDescriptor) { d.ResultEndpointID = "unknown" }},
		{name: "namespace", change: func(d *FleetGitDescriptor) { d.ResultRef = "refs/tags/outside" }},
		{name: "main", change: func(d *FleetGitDescriptor) { d.ResultRef = "refs/heads/main" }},
		{name: "short OID", change: func(d *FleetGitDescriptor) { d.BaseOID = "abcdef0" }},
		{name: "invalid OID", change: func(d *FleetGitDescriptor) { d.BaseOID = strings.Repeat("z", 40) }},
		{name: "zero OID", change: func(d *FleetGitDescriptor) { d.BaseOID = strings.Repeat("0", 40) }},
		{name: "mismatched result generation", change: func(d *FleetGitDescriptor) { d.ResultRef = "refs/heads/weft/results/fleet-run/attempt-2-g8" }},
		{name: "mismatched result attempt", change: func(d *FleetGitDescriptor) { d.ResultRef = "refs/heads/weft/results/fleet-run/attempt-3-g9" }},
		{name: "mismatched result run", change: func(d *FleetGitDescriptor) { d.ResultRef = "refs/heads/weft/results/other-run/attempt-2-g9" }},
		{name: "source is not a full ref", change: func(d *FleetGitDescriptor) { d.SourceRef = "source" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			descriptor := fleetGitTestDescriptor(strings.Repeat("a", 40))
			endpoints := map[string]string{"source": "ssh://source.example/repo", "results": "ssh://results.example/repo"}
			if test.endpointID != "" {
				endpoints[test.endpointID] = test.endpointURL
			}
			if test.change != nil {
				test.change(&descriptor)
			}
			err := descriptor.Validate(fleetGitTestBinding(), endpoints)
			if test.name == "valid" {
				if err != nil {
					t.Fatalf("valid descriptor refused: %v", err)
				}
			} else if err == nil {
				t.Fatal("invalid descriptor accepted")
			}
		})
	}
}

func TestFleetGitTransferDefaults(t *testing.T) {
	got := DefaultFleetGitTransferConfig()
	if got.TransferTimeout != 30*time.Second || got.VerifyTimeout != 5*time.Second ||
		got.Attempts != 2 || got.OperationTimeout != 75*time.Second {
		t.Fatalf("transfer defaults = %+v, want 30s transfer, 5s verify, 2 attempts and a 75s cap", got)
	}
}

type fleetGitFixture struct {
	checkout, source, results string
	binding                   RunBinding
	descriptor                FleetGitDescriptor
	config                    FleetGitConfig
}

func newFleetGitFixture(t *testing.T) fleetGitFixture {
	t.Helper()
	requireUnixWorktreeLock(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_DEFAULT_HASH", "sha1")
	t.Setenv("LC_ALL", "C")

	root := t.TempDir()
	f := fleetGitFixture{
		checkout: filepath.Join(root, "checkout"), source: filepath.Join(root, "source.git"),
		results: filepath.Join(root, "results.git"), binding: fleetGitTestBinding(),
	}
	gitfixture.Init(t, f.checkout, gitfixture.InitOptions{})
	managedCommit(t, f.checkout, "base")
	base := gitfixture.Run(t, f.checkout, "rev-parse", "HEAD")
	f.descriptor = fleetGitTestDescriptor(base)
	gitfixture.Run(t, root, "init", "--bare", f.source)
	gitfixture.Run(t, root, "init", "--bare", f.results)
	gitfixture.Run(t, f.checkout, "push", f.source, "HEAD:"+fleetGitSourceRef)
	f.config = FleetGitConfig{
		CacheRoot: filepath.Join(root, "cache"),
		Endpoints: map[string]string{"source": fleetGitFileURL(f.source), "results": fleetGitFileURL(f.results)},
		Transfer: FleetGitTransferConfig{
			TransferTimeout: 30 * time.Second, VerifyTimeout: 5 * time.Second, Attempts: 2,
			OperationTimeout: 75 * time.Second, RetryBackoff: time.Millisecond,
		},
	}
	return f
}

func (f fleetGitFixture) adapter(t *testing.T) *FleetGitAdapter {
	t.Helper()
	adapter, err := NewFleetGitAdapter(f.config)
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func requireFleetGitError(t *testing.T, err error, code, phase string) {
	t.Helper()
	var typed *FleetGitError
	if !errors.As(err, &typed) || typed.Code != code || (phase != "" && typed.Phase != phase) {
		t.Fatalf("got %T %v, want fleet Git error %s, phase %q", err, err, code, phase)
	}
}

func (f fleetGitFixture) unrelatedTip(t *testing.T) string {
	t.Helper()
	return gitfixture.Run(t, f.checkout, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "commit-tree", "HEAD^{tree}", "-m", "unrelated root")
}

func TestFleetGitFetchExactBase(t *testing.T) {
	f := newFleetGitFixture(t)
	managedCommit(t, f.checkout, "advanced source")
	gitfixture.Run(t, f.checkout, "push", f.source, "HEAD:"+fleetGitSourceRef)

	source, err := f.adapter(t).FetchBase(t.Context(), f.binding, f.descriptor)
	if err != nil {
		t.Fatalf("fetch frozen base despite advanced tip: %v", err)
	}
	cache, err := filepath.EvalSymlinks(f.config.CacheRoot)
	if err != nil {
		t.Fatal(err)
	}
	cachedRepo, err := filepath.EvalSymlinks(source.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cachedRepo) || !pathInsideWorktree(cache, cachedRepo) {
		t.Fatalf("repository %q is outside cache %q", cachedRepo, cache)
	}
	for _, path := range []string{cache, cachedRepo} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("cache directory %q is not private: %v", path, info.Mode())
		}
	}
	if got := gitfixture.Run(t, cachedRepo, "rev-parse", "--verify", f.descriptor.BaseOID+"^{commit}"); got != f.descriptor.BaseOID || source.BaseOID != got {
		t.Fatalf("base from cache = %s, returned %s, want %s", got, source.BaseOID, f.descriptor.BaseOID)
	}
}

func TestFleetGitFetchFailure(t *testing.T) {
	t.Run("unreachable remote", func(t *testing.T) {
		f := newFleetGitFixture(t)
		f.config.Endpoints[f.descriptor.SourceEndpointID] = fleetGitFileURL(filepath.Join(t.TempDir(), "missing.git"))
		_, err := f.adapter(t).FetchBase(t.Context(), f.binding, f.descriptor)
		requireFleetGitError(t, err, FleetGitFetchFailed, "fetch")
	})
	t.Run("base reachable only from a different ref", func(t *testing.T) {
		f := newFleetGitFixture(t)
		f.descriptor.BaseOID = f.unrelatedTip(t)
		gitfixture.Run(t, f.checkout, "push", f.source, f.descriptor.BaseOID+":refs/heads/unrelated")
		_, err := f.adapter(t).FetchBase(t.Context(), f.binding, f.descriptor)
		requireFleetGitError(t, err, FleetGitBaseUnavailable, "")
	})
}

func TestFleetGitWarmCacheRechecksReachability(t *testing.T) {
	f := newFleetGitFixture(t)
	adapter := f.adapter(t)
	source, err := adapter.FetchBase(t.Context(), f.binding, f.descriptor)
	if err != nil {
		t.Fatalf("populate warm cache: %v", err)
	}
	gitfixture.Run(t, f.checkout, "push", f.source, f.descriptor.BaseOID+":refs/heads/old-base")
	gitfixture.Run(t, f.checkout, "push", f.source, "+"+f.unrelatedTip(t)+":"+fleetGitSourceRef)
	gitfixture.Run(t, source.Repository, "cat-file", "-e", f.descriptor.BaseOID+"^{commit}")

	_, err = adapter.FetchBase(t.Context(), f.binding, f.descriptor)
	requireFleetGitError(t, err, FleetGitBaseUnavailable, "")
}

func TestFleetGitPushCreatesReservedRef(t *testing.T) {
	f := newFleetGitFixture(t)
	managedCommit(t, f.checkout, "result")
	head := gitfixture.Run(t, f.checkout, "rev-parse", "HEAD")

	err := f.adapter(t).PushResult(t.Context(), f.binding, f.descriptor, f.checkout, FleetGitPush{Ref: f.descriptor.ResultRef, HeadOID: head})
	if err != nil {
		t.Fatalf("first push to reserved ref: %v", err)
	}
	if got := gitfixture.Run(t, f.results, "rev-list", "--parents", "-1", f.descriptor.ResultRef); got != head+" "+f.descriptor.BaseOID {
		t.Fatalf("published head and parent = %q, want %s %s", got, head, f.descriptor.BaseOID)
	}
	if got := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname)"); got != f.descriptor.ResultRef {
		t.Fatalf("published refs = %q, want %q", got, f.descriptor.ResultRef)
	}
}

func TestFleetGitPushRefusals(t *testing.T) {
	for _, name := range []string{"main", "force", "delete", "other reserved ref", "preexisting equal", "preexisting different"} {
		t.Run(name, func(t *testing.T) {
			f := newFleetGitFixture(t)
			managedCommit(t, f.checkout, "result")
			push := FleetGitPush{Ref: f.descriptor.ResultRef, HeadOID: gitfixture.Run(t, f.checkout, "rev-parse", "HEAD")}
			switch name {
			case "main":
				push.Ref = "refs/heads/main"
			case "force":
				push.Force = true
			case "delete":
				push.Delete = true
			case "other reserved ref":
				push.Ref = "refs/heads/weft/results/other-run/attempt-2-g9"
			case "preexisting equal":
				gitfixture.Run(t, f.checkout, "push", f.results, push.HeadOID+":"+push.Ref)
			case "preexisting different":
				// The proposed update is fast-forward, so ordinary Git safety would allow it.
				gitfixture.Run(t, f.checkout, "push", f.results, f.descriptor.BaseOID+":"+push.Ref)
			}
			refs := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname) %(objectname)")
			err := f.adapter(t).PushResult(t.Context(), f.binding, f.descriptor, f.checkout, push)
			requireFleetGitError(t, err, FleetGitResultRefRefused, "")
			if got := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname) %(objectname)"); got != refs {
				t.Fatalf("refusal changed remote refs from %q to %q", refs, got)
			}
		})
	}
}
