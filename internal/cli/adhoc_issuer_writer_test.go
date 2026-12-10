package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type issuerBlockedOutput struct {
	entered chan struct{}
	proceed chan struct{}
	bytes.Buffer
}

func (w *issuerBlockedOutput) Write(raw []byte) (int, error) {
	close(w.entered)
	<-w.proceed
	return w.Buffer.Write(raw)
}

func TestIssuerContextWriterProgressDuringRPCAndOutput(t *testing.T) {
	for _, stage := range []string{"rpc", "output"} {
		t.Run(stage, func(t *testing.T) {
			mode := ""
			if stage == "rpc" {
				mode = "contract-hold"
			}
			f := newIssuerProcessFixture(t, mode, true)
			authority, err := adhoclease.Open(t.Context(), f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = authority.Close() }()
			// Intentional fixture retirement allows actual rotation, rather than
			// accepting a busy/refused writer as evidence of progress.
			if err := authority.Fence(t.Context(), f.grant); err != nil {
				t.Fatal(err)
			}
			before, err := authority.ReferenceBootstrapForKey(t.Context(), issuerFixtureID, "")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cmd := &cobra.Command{}
			// This direct handler invocation supplies Execute's composition input.
			cmd.SetContext(ctx)
			inputs := runtimepath.Capture()
			cmd.Flags().String("plugin", issuerFixtureID, "")
			cmd.Flags().String("root", f.root, "")
			cmd.Flags().Bool("json", true, "")
			var ordinary bytes.Buffer
			blocked := &issuerBlockedOutput{entered: make(chan struct{}), proceed: make(chan struct{})}
			var output io.Writer = &ordinary
			if stage == "output" {
				output = blocked
			}
			cmd.SetOut(output)
			finished := make(chan error, 1)
			go func() { finished <- runIssuerContext(cmd, nil, inputs) }()
			if stage == "rpc" {
				issuerWaitForFile(t, ctx, f.trace+".waiting")
			} else {
				select {
				case <-blocked.entered:
				case <-ctx.Done():
					t.Fatal("export never reached output barrier")
				}
			}
			// Real rotation needs the native continuity lock and commits two
			// authority transitions. It must finish while export is still stalled.
			writerCtx, writerCancel := context.WithTimeout(ctx, 2*time.Second)
			err = authority.RotateReferenceIssuer(writerCtx)
			writerCancel()
			if stage == "rpc" {
				if releaseErr := writeIssuerFixtureFile(f.trace+".proceed", []byte("release"), 0600); releaseErr != nil {
					t.Fatal(releaseErr)
				}
			} else {
				close(blocked.proceed)
			}
			if err != nil {
				t.Fatalf("export retained authority lock/transaction during %s: %v", stage, err)
			}
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			after, err := authority.ReferenceBootstrapForKey(ctx, issuerFixtureID, "")
			if err != nil {
				t.Fatal(err)
			}
			if issuerEpoch(before.Keys) == issuerEpoch(after.Keys) {
				t.Fatal("acknowledged rotation was lost")
			}
			raw := ordinary.Bytes()
			if stage == "output" {
				raw = blocked.Bytes()
			}
			var exported plugin.AdhocIssuerContext
			if err := json.Unmarshal(raw, &exported); err != nil {
				t.Fatal(err)
			}
			want := issuerEpoch(after.Keys)
			if stage == "output" {
				want = issuerEpoch(before.Keys)
			}
			if issuerEpoch(exported.IssuerContext.Keys) != want {
				t.Fatal("export mixed its authority snapshot with the later writer")
			}
			if err := authority.RotateReferenceIssuer(ctx); err != nil {
				t.Fatal("writer could not continue after export")
			}
		})
	}
}

func issuerWaitForFile(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("provider never reached contract barrier")
		case <-tick.C:
			if _, err := readIssuerFixtureFile(path); err == nil {
				return
			}
		}
	}
}

func issuerEpoch(keys map[string]daemonproto.AdhocVerificationKey) string {
	for _, key := range keys {
		return key.IssuerEpoch
	}
	return ""
}
