//go:build unix

package e2eutil

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The helper is a separate process with durable external request evidence.
// Its client mode is also used by the scripted executor; no hosting account is used.
func PublicationHostHelper() bool {
	mode := os.Getenv("WEFT_PUBLICATION_HELPER")
	if mode == "" {
		return false
	}
	if mode == "client" {
		address, action, err := publicationLoopbackEndpoint(os.Getenv("WEFT_PUBLICATION_URL"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		// The URL stays fixed; the transport can only dial the validated numeric
		// loopback endpoint, regardless of proxy settings or request authority.
		dialer := net.Dialer{}
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", address)
		}}
		defer transport.CloseIdleConnections()
		client := http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		endpoint := "http://127.0.0.1/create"
		if action == "/delete" {
			endpoint = "http://127.0.0.1/delete"
		}
		response, err := client.Post(endpoint, "application/json", strings.NewReader("{}"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil || response.StatusCode != http.StatusOK {
			os.Exit(2)
		}
		return true
	}
	temporary, relative, err := PublicationFixtureRoot(os.Getenv("WEFT_PUBLICATION_HOST_DIR"))
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := temporary.Close(); err != nil {
			panic(err)
		}
	}()
	root, err := temporary.OpenRoot(relative)
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			panic(err)
		}
	}()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	if err := WritePublicationFile(root, "url", []byte("http://"+listener.Addr().String()), 0600); err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || (r.URL.Path != "/create" && r.URL.Path != "/delete") {
			http.Error(w, "bad fixture request", 400)
			return
		}
		f, err := root.OpenFile("ledger", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err == nil {
			_, err = f.WriteString(r.URL.Path + "\n")
			if err == nil {
				err = f.Sync()
			}
			errClose := f.Close()
			if err == nil {
				err = errClose
			}
		}
		if err != nil {
			http.Error(w, "ledger failed", 500)
			return
		}
		state := "empty"
		if r.URL.Path == "/create" {
			state = "open"
		}
		if err := WritePublicationFile(root, "state", []byte(state), 0600); err != nil {
			http.Error(w, "state failed", 500)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	server := http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := server.Serve(listener); err != nil {
		panic(err)
	}
	return true
}

// Reconstruct the client endpoint from a fixed numeric loopback address and a
// validated port/action. Redirects are separately refused by the client.
func publicationLoopbackEndpoint(raw string) (string, string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", "", err
	}
	if parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", "", fmt.Errorf("hosting fixture requires a loopback HTTP endpoint")
	}
	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", "", fmt.Errorf("hosting fixture requires a valid port")
	}
	action := ""
	switch parsed.Path {
	case "/create":
		action = "/create"
	case "/delete":
		action = "/delete"
	default:
		return "", "", fmt.Errorf("unsupported hosting fixture action")
	}
	return net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10)), action, nil
}

type PublicationHost struct{ Dir, URL, Binary string }

func NewPublicationHost(t *testing.T) *PublicationHost {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := &PublicationHost{Dir: t.TempDir(), Binary: binary}
	cmd := exec.Command(binary, "-test.run=^$")
	cmd.Env = append(os.Environ(), "WEFT_PUBLICATION_HELPER=server", "WEFT_PUBLICATION_HOST_DIR="+h.Dir)
	// The server serves until stopped. Its own recorded process group lets the
	// harness watchdog reap it when this test process dies without cleanup.
	exited, _, err := StartInProcessGroup(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { StopProcessGroup(t, cmd, exited) })
	deadline := time.After(10 * time.Second)
	for h.URL == "" {
		data, _ := os.ReadFile(filepath.Join(h.Dir, "url"))
		h.URL = string(data)
		if h.URL != "" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("hosting fixture did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	h.request(t, "/create")
	if data, _ := os.ReadFile(filepath.Join(h.Dir, "state")); string(data) != "open" {
		t.Fatal("hosting positive control did not create")
	}
	h.request(t, "/delete")
	return h
}
func (h *PublicationHost) request(t *testing.T, path string) {
	t.Helper()
	cmd := exec.Command(h.Binary, "-test.run=^$")
	cmd.Env = append(os.Environ(), "WEFT_PUBLICATION_HELPER=client", "WEFT_PUBLICATION_URL="+h.URL+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hosting control failed: %v %s", err, out)
	}
}
func (h *PublicationHost) AssertNoCreates(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.Dir, "ledger"))
	if err != nil || string(data) != "/create\n/delete\n" {
		t.Fatalf("unexpected hosting create requests: %q %v", data, err)
	}
	if state, _ := os.ReadFile(filepath.Join(h.Dir, "state")); string(state) != "empty" {
		t.Fatalf("unexpected hosting record: %s", state)
	}
}
