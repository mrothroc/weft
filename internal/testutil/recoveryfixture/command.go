package recoveryfixture

import (
	"bytes"
	"context"
	"testing"

	"github.com/spf13/cobra"
)

func Call(t *testing.T, ctx context.Context, cmd *cobra.Command, bind func() func(), args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetContext(ctx)
	restore := bind()
	t.Cleanup(restore)
	t.Cleanup(func() { cmd.SetOut(nil); cmd.SetErr(nil); cmd.SetContext(context.Background()) })
	if err := cmd.ParseFlags(args); err != nil {
		return out.String(), err
	}
	if cmd.Args != nil {
		if err := cmd.Args(cmd, cmd.Flags().Args()); err != nil {
			return out.String(), err
		}
	}
	err := cmd.RunE(cmd, cmd.Flags().Args())
	return out.String(), err
}
