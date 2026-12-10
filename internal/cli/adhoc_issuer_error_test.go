package cli

import (
	"errors"
	"io"
	"strconv"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Copy only static metadata into a fresh Cobra tree. RunE is a witness: parse
// failures must be typed at their origin without reaching runtime startup or
// relying on executeIssuerContext's old catch-all conversion.
func TestAdhocIssuerArgumentErrorKinds(t *testing.T) {
	for _, leaf := range []struct {
		command *cobra.Command
		kind    string
		boolean string
	}{
		{adhocEnrollCmd, "adhoc_enrollment_invalid_argument", "rotate"},
		{issuerContextCmd, "adhoc_issuer_context_invalid_argument", "json"},
	} {
		t.Run(leaf.command.Name(), func(t *testing.T) {
			for _, tc := range []struct {
				name string
				args []string
			}{
				{"unknown-flag", []string{"--unrecognized-5671"}},
				{"missing-value", []string{"--root"}},
				{"malformed-boolean", []string{"--" + leaf.boolean + "=not-a-bool"}},
				{"positional", []string{"extra"}},
				{"valid", []string{"--root", t.TempDir(), "--json"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					called := false
					cmd := newAdhocErrorTestCommand(t, leaf.command, func(*cobra.Command, []string) error {
						called = true
						return nil
					})
					cmd.SetArgs(tc.args)
					err := cmd.Execute()
					if tc.name == "valid" {
						if err != nil || !called {
							t.Fatalf("valid parse did not reach RunE: called=%t err=%v", called, err)
						}
						return
					}
					if called {
						t.Fatal("invalid parse/arguments reached RunE")
					}
					var typed interface {
						ErrorKind() string
						ErrorCode() string
					}
					if !errors.As(err, &typed) {
						t.Fatalf("untyped Cobra %s failure: %T: %v", tc.name, err, err)
					}
					if typed.ErrorKind() != leaf.kind || typed.ErrorCode() != "INVALID_PARAMS" {
						t.Fatalf("parse/argument kind=%q code=%q; want %s / INVALID_PARAMS", typed.ErrorKind(), typed.ErrorCode(), leaf.kind)
					}
				})
			}
		})
	}
}

func newAdhocErrorTestCommand(t *testing.T, source *cobra.Command, run func(*cobra.Command, []string) error) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: source.Use, Args: source.Args, RunE: run, SilenceErrors: true, SilenceUsage: true}
	cmd.SetContext(t.Context())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetFlagErrorFunc(source.FlagErrorFunc())
	source.Flags().VisitAll(func(flag *pflag.Flag) {
		switch flag.Value.Type() {
		case "string":
			cmd.Flags().String(flag.Name, flag.DefValue, flag.Usage)
		case "bool":
			value, err := strconv.ParseBool(flag.DefValue)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Flags().Bool(flag.Name, value, flag.Usage)
		default:
			t.Fatalf("unsupported static fixture flag --%s type %s", flag.Name, flag.Value.Type())
		}
	})
	return cmd
}
