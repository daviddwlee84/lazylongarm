package cli

import (
	"context"

	"encoding/json"
	"fmt"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/hubjournal"
	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
	"github.com/spf13/cobra"
)

func hubLogsCommand(o *options) *cobra.Command {
	var hubID, level, match string
	var opts hubjournal.Options
	c := &cobra.Command{
		Use:   "logs",
		Short: "Read or follow the Hub's systemd journal over SSH",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.Lines < 0 || opts.Lines > 10000 {
				return usage("lines must be between 0 and 10000")
			}
			filter, err := hubjournal.NewFilter(level, match)
			if err != nil {
				return usage("%v", err)
			}
			h, err := o.requireHub(hubID)
			if err != nil {
				return err
			}
			if h.SSHHost == "" {
				return usage("hub %s has no SSH host; configure its SSH alias to read Hub logs", h.ID)
			}
			ctx := cmd.Context()
			if !opts.Follow {
				var cancel func()
				ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
			}
			out := cmd.OutOrStdout()
			encoder := json.NewEncoder(out)
			th := theme.New(o.colorEnabled(out) && !o.json, true)
			return hubjournal.Read(ctx, h.SSHHost, opts, func(e hubjournal.Entry) error {
				if !filter.Matches(e) {
					return nil
				}
				if o.json {
					return encoder.Encode(e)
				}
				_, err := fmt.Fprintln(out, hubjournal.Render(e, th, "2006-01-02 15:04:05 MST"))
				return err
			})
		},
	}
	c.Flags().StringVar(&hubID, "hub", "", "Hub id (default: the default Hub)")
	c.Flags().IntVarP(&opts.Lines, "lines", "n", hubjournal.DefaultLines, "number of recent journal entries to read before filtering")
	c.Flags().BoolVarP(&opts.Follow, "follow", "f", false, "stream new journal entries")
	c.Flags().StringVar(&opts.Since, "since", "", "show entries since this time (journalctl syntax, e.g. '30 minutes ago')")
	c.Flags().StringVar(&level, "level", "", "minimum severity: debug, info, warn, or error")
	c.Flags().StringVar(&match, "match", "", "case-insensitive literal text to match")
	return c
}
