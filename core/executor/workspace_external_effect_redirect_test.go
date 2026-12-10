package executor

import (
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestEffectAdvertisementRedirectPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, source, scope, value string
		rewrite                    bool
	}{
		{"protected-generic", "global", "", "true", false},
		{"stock-host", "system", "https://observer.invalid", "initial", false},
		{"stock-exact", "global", "https://observer.invalid/team/repo.git", "true", false},
		{"stock-rewritten", "include", "https://reader@observer.invalid/team/repo.git/", "initial", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHybridGit(t)
			dir := t.TempDir()
			global, system := filepath.Join(dir, "global"), filepath.Join(dir, "system")
			log, mode := filepath.Join(dir, "policy"), filepath.Join(dir, "mode")
			source := baselineSource(t)
			t.Setenv("GIT_CONFIG_GLOBAL", global)
			t.Setenv("GIT_CONFIG_SYSTEM", system)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
			oid := baselineGit(t, source, "rev-parse", "HEAD")
			destination := "https://observer.invalid/team/repo.git"
			globalConfig := ""
			if tc.rewrite {
				destination = "https://alias.invalid/repo.git"
				globalConfig = "[url \"https://reader@observer.invalid/team/\"]\ninsteadOf = https://alias.invalid/\n"
			}
			section := "[http]"
			if tc.scope != "" {
				section = fmt.Sprintf("[http %q]", tc.scope)
			}
			redirectConfig := section + "\nfollowRedirects = " + tc.value + "\n"
			systemConfig := ""
			switch tc.source {
			case "global":
				globalConfig += redirectConfig
			case "system":
				systemConfig = redirectConfig
			case "include":
				baselineWrite(t, filepath.Join(dir, "included"), []byte(redirectConfig), 0600)
				globalConfig += "[include]\npath = included\n"
			}
			baselineWrite(t, global, []byte(globalConfig), 0600)
			baselineWrite(t, system, []byte(systemConfig), 0600)
			baselineGit(t, source, "remote", "add", "origin", destination)
			installEffectRedirectTestGit(t, log, fmt.Sprintf(`
  if [ "$(cat %s)" = redirect ]; then
    printf "fatal: unable to access '%%s/': The requested URL returned error: 302\n" "$resolved" >&2
    exit 128
  fi
  printf '%%s\trefs/heads/main\n' %s
  exit 0
`, shellQuoteForHybridTest(mode), oid))
			assertRefusal := func(t *testing.T, err error) {
				t.Helper()
				got, readErr := os.ReadFile(log)
				if readErr != nil || strings.TrimSpace(string(got)) != "false" {
					t.Errorf("effective followRedirects = %q, want false (log error: %v)", strings.TrimSpace(string(got)), readErr)
				}
				var command *GitObservationError
				endpoint := selectEffectEndpoint(err)
				if !errors.As(err, &command) || endpoint == nil || endpoint.reason() != "remote_advertisement_redirect_refused" {
					t.Errorf("expected named redirect refusal, got %v", err)
				}
			}
			t.Run("baseline", func(t *testing.T) {
				baselineWrite(t, mode, []byte("redirect"), 0600)
				snapshot, err := newEffectSnapshot(t.Context(), source, effectOptions(t.Context()))
				if snapshot != nil {
					snapshot.close()
				}
				assertRefusal(t, err)
			})
			t.Run("postcheck", func(t *testing.T) {
				// Obtain the baseline before installing the operator setting
				// under test. The postcheck must read the current config.
				baselineWrite(t, global, nil, 0600)
				baselineWrite(t, system, nil, 0600)
				baselineWrite(t, mode, []byte("allow"), 0600)
				snapshot, err := newEffectSnapshot(t.Context(), source, effectOptions(t.Context()))
				if err != nil {
					t.Fatal(err)
				}
				defer snapshot.close()
				baselineWrite(t, global, []byte(globalConfig), 0600)
				baselineWrite(t, system, []byte(systemConfig), 0600)
				baselineWrite(t, mode, []byte("redirect"), 0600)
				baselineWrite(t, log, nil, 0600)
				_, err = snapshot.postcheck(t.Context(), source, effectOptions(t.Context()))
				assertRefusal(t, err)
			})
		})
	}
}

// Check the effective policy with real Git before any fixture transport runs.
func installEffectRedirectTestGit(t *testing.T, log, read string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	installHybridGitTestWrapper(t, git, fmt.Sprintf(`
case " $* " in
  *" ls-remote --refs "*)
    [ "$#" = 6 ] && [ "$1" = -c ] && [ "$3" = ls-remote ] && [ "$4" = --refs ] || exit 90
    resolved=$(%[1]s "$1" "$2" ls-remote --get-url -- "$6") || exit 91
    policy=$(%[1]s "$1" "$2" config --get-urlmatch http.followRedirects "${resolved%%/}/") || exit 92
    printf '%%s\n' "$policy" > %[2]s
    [ "$policy" = false ] || exit 93
    %[3]s
    ;;
esac
`, shellQuoteForHybridTest(git), shellQuoteForHybridTest(log), read))
}

func TestEffectAdvertisementRedirectHTTPS(t *testing.T) {
	for _, mode := range []string{"protected-generic", "stock-exact", "stock-host"} {
		for _, phase := range []string{"baseline", "postcheck"} {
			t.Run(mode+"/"+phase, func(t *testing.T) {
				isolateHybridGit(t)
				source := baselineSource(t)
				repo := t.TempDir()
				bare := filepath.Join(repo, "destination.git")
				baselineGit(t, "", "clone", "-q", "--bare", source, bare)
				baselineGit(t, bare, "update-server-info")
				var targetRequests []string
				var mu sync.Mutex
				target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					targetRequests = append(targetRequests, r.Header.Get("Authorization"))
					mu.Unlock()
					http.Error(w, "unexpected request", http.StatusForbidden)
				}))
				defer target.Close()
				var redirect atomic.Bool
				var authenticatedRedirects atomic.Int32
				files := http.FileServer(http.Dir(repo))
				origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if user, password, ok := r.BasicAuth(); !ok || user != "fixture-user" || password != "fixture-password" {
						w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					if redirect.Load() {
						authenticatedRedirects.Add(1)
						http.Redirect(w, r, target.URL+r.URL.RequestURI(), http.StatusFound)
						return
					}
					files.ServeHTTP(w, r)
				}))
				defer origin.Close()
				dir := t.TempDir()
				fixture := privateEffectRemote{url: origin.URL + "/destination.git", ca: filepath.Join(dir, "ca.pem")}
				cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw})
				cert = append(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: target.Certificate().Raw})...)
				baselineWrite(t, fixture.ca, cert, 0600)
				helperLog := fixture.operatorConfig(t, true)
				// operatorConfig writes its global config beside the helper log.
				global := filepath.Join(filepath.Dir(helperLog), "gitconfig")
				config, err := os.ReadFile(global)
				if err != nil {
					t.Fatal(err)
				}
				settings := "[http]\nfollowRedirects = true\n"
				switch mode {
				case "stock-exact":
					settings = fmt.Sprintf("[http %q]\nfollowRedirects = true\n", fixture.url)
				case "stock-host":
					settings = fmt.Sprintf("[http %q]\nfollowRedirects = initial\n", origin.URL)
				}
				baselineWrite(t, global, append(config, settings...), 0600)
				baselineGit(t, source, "remote", "add", "origin", fixture.url)

				redirect.Store(phase == "baseline")
				snapshot, err := newEffectSnapshot(t.Context(), source, effectOptions(t.Context()))
				if snapshot != nil {
					defer snapshot.close()
				}
				if phase == "postcheck" {
					if err != nil {
						t.Fatal(err)
					}
					baselineWrite(t, helperLog, nil, 0600)
					redirect.Store(true)
					_, err = snapshot.postcheck(t.Context(), source, effectOptions(t.Context()))
				}
				endpoint := selectEffectEndpoint(err)
				if endpoint == nil || endpoint.reason() != "remote_advertisement_redirect_refused" {
					t.Errorf("expected named redirect refusal, got %v", err)
				}
				helperCalls, err := os.ReadFile(helperLog)
				if err != nil || !strings.Contains(string(helperCalls), "get\n") || authenticatedRedirects.Load() == 0 {
					t.Errorf("fixture origin did not return a redirect after helper authentication: %v", err)
				}
				mu.Lock()
				defer mu.Unlock()
				// The sentinel credential must never reach the redirect target.
				for _, auth := range targetRequests {
					if strings.Contains(auth, "Basic ") {
						t.Errorf("redirect target received a credential: %q", auth)
					}
				}
				if len(targetRequests) != 0 {
					t.Errorf("redirect target received %d requests", len(targetRequests))
				}
			})
		}
	}
}

func TestEffectScopedRedirectKey(t *testing.T) {
	for key, want := range map[string]bool{
		"http.followredirects":                                        false,
		"http.https://observer.invalid.followredirects":               true,
		"http.https://observer.invalid/team/repo.git.followredirects": true,
		"http.sslcainfo":        false,
		"https.followredirects": false,
	} {
		if got := (effectCredentialEntry{key: key}).scopedRedirect(); got != want {
			t.Errorf("scopedRedirect(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestSelectEffectEndpointPrefersRedirectPolicy(t *testing.T) {
	unreadable := &effectEndpointFailure{locator: "first", err: errors.New("network")}
	for _, reason := range []string{effectRedirectRefused, effectRedirectPolicyUnavailable} {
		policy := &effectEndpointFailure{locator: "second", err: &GitObservationError{refFailure: reason}}
		if got := selectEffectEndpoint(errors.Join(unreadable, policy)); got != policy {
			t.Errorf("%s: selected %v, want the redirect policy failure", reason, got)
		}
	}
}
