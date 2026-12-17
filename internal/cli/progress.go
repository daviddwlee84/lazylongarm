package cli

import (
	"io"

	"github.com/daviddwlee84/lazylongarm/internal/progress"
	"github.com/spf13/cobra"
)

func (o *options) diagnostics(cmd *cobra.Command) io.Writer {
	if o.json {
		return io.Discard
	}
	return progress.New(cmd.ErrOrStderr())
}

func (o *options) waiting(cmd *cobra.Command, label string) func() {
	return progress.Start(cmd.Context(), o.diagnostics(cmd), label)
}
