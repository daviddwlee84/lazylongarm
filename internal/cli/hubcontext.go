package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

type clientRow struct {
	ID        string `json:"id"`
	Address   string `json:"address"`
	ConfigDir string `json:"config_dir"`
	Default   bool   `json:"default"`
	Active    bool   `json:"active"`
	Problem   string `json:"problem,omitempty"`
}

func hubListCommand(o *options) *cobra.Command {
	return &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List client hubs and check local membership (no network)", Args: noArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := o.loadConfig(); err != nil {
			return err
		}
		cfg := o.cfg
		active := o.hubID
		if active == "" {
			active = cfg.DefaultID()
		}
		rows := make([]clientRow, 0, len(cfg.Hubs))
		for _, h := range cfg.Hubs {
			dir, err := hubshare.CheckClient(cfg, h)
			row := clientRow{ID: h.ID, Address: h.Address, ConfigDir: dir, Default: h.ID == cfg.DefaultID(), Active: h.ID == active}
			if err != nil {
				row.Problem = err.Error()
			}
			rows = append(rows, row)
		}
		out := cmd.OutOrStdout()
		if o.json {
			return writeJSON(out, map[string]any{"hubs": rows, "active_hub": active, "default_hub": cfg.DefaultID()})
		}
		if len(rows) == 0 {
			fmt.Fprintln(out, "No hubs yet. Run lazylongarm hub import or hub setup.")
		}
		if _, ok := cfg.Hub(active); active != "" && !ok {
			fmt.Fprintf(out, "Unknown selection %q; check --hub or LAZYLONGARM_HUB.\n", active)
		}
		for _, r := range rows {
			label := r.ID
			if r.Active {
				label += " (active)"
			}
			if r.Default {
				label += " (default)"
			}
			state := "local membership matches"
			if r.Problem != "" {
				state = r.Problem
			}
			fmt.Fprintf(out, "%s  %s\n  %s — %s\n", label, r.Address, r.ConfigDir, state)
		}
		return nil
	}}
}

type defaultChange struct {
	From    string   `json:"from"`
	To      string   `json:"to"`
	Address string   `json:"address"`
	Dir     string   `json:"config_dir"`
	CA      string   `json:"-"`
	Keep    []string `json:"keep_on_previous,omitempty"`
}

func previewDefault(cfg *config.Config, id string) (defaultChange, error) {
	h, ok := cfg.Hub(id)
	if !ok || id == "" {
		return defaultChange{}, usage("no hub %q; see `lazylongarm hub list`", id)
	}
	dir, err := hubshare.CheckClient(cfg, *h)
	if err != nil {
		return defaultChange{}, usage("hub %q: %v", id, err)
	}
	ch := defaultChange{From: cfg.DefaultID(), To: id, Address: h.Address, Dir: dir, CA: h.CAFingerprint}
	if ch.From != id {
		for _, t := range cfg.Targets {
			if t.Hub == "" {
				ch.Keep = append(ch.Keep, "target "+t.ID)
			}
		}
		for _, f := range cfg.Forwards {
			if f.Hub == "" {
				ch.Keep = append(ch.Keep, "forward "+f.Name)
			}
		}
	}
	return ch, nil
}

func (ch defaultChange) apply(c *config.Config) error {
	now, err := previewDefault(c, ch.To)
	if err != nil {
		return err
	}
	if now.From != ch.From || now.Address != ch.Address || now.Dir != ch.Dir || now.CA != ch.CA || !slices.Equal(now.Keep, ch.Keep) {
		return fmt.Errorf("hub selection or affected entries changed; review again: %w", config.ErrConflict)
	}
	for i := range c.Targets {
		if c.Targets[i].Hub == "" {
			c.Targets[i].Hub = ch.From
		}
	}
	for i := range c.Forwards {
		if c.Forwards[i].Hub == "" {
			c.Forwards[i].Hub = ch.From
		}
	}
	c.DefaultHub = ch.To
	return nil
}

func hubUseCommand(o *options) *cobra.Command {
	var yes, preview bool
	c := &cobra.Command{Use: "use <id>", Short: "Save the default client hub (use --hub instead for one command)", Args: cobra.ExactArgs(1), ValidArgsFunction: o.completeHubID, RunE: func(cmd *cobra.Command, args []string) error {
		if err := o.loadConfig(); err != nil {
			return err
		}
		id := args[0]
		if cmd.Parent().Name() == "profile" {
			id = o.cfg.ProfileID(id)
			if id == "" {
				return usage("unknown client profile %q", args[0])
			}
		}
		ch, err := previewDefault(o.cfg, id)
		if err != nil {
			return err
		}
		change := ch.From != ch.To
		detail := fmt.Sprintf("Default client: %s → %s (%s)\n%s", ch.From, ch.To, ch.Address, ch.Dir)
		if cmd.Parent().Name() == "profile" {
			from, _ := o.cfg.Hub(ch.From)
			to, _ := o.cfg.Hub(ch.To)
			detail = fmt.Sprintf("Default profile: %s → %s (%s)\n%s", from.ProfileName(), to.ProfileName(), ch.Address, ch.Dir)
			if p := to.Profile; p != nil {
				detail += "\n" + p.User + " (" + p.Role + ")"
			}
		}
		if len(ch.Keep) > 0 {
			detail += "\nKeep on " + ch.From + ": " + strings.Join(ch.Keep, ", ")
		}
		detail += "\nRunning jobs, workers, services and SSH aliases will not change."
		if o.hubID != "" && o.hubID != ch.To {
			detail += "\nTemporary profile or hub selections still take precedence."
		}
		if change && !preview {
			if !yes {
				if !o.interactive(cmd) {
					return usage("review with --dry-run and pass --yes to change the default hub")
				}
				ok, err := wizard.Confirm(cmd.Context(), "Save default hub?", detail, cmd.InOrStdin(), cmd.OutOrStdout())
				if err != nil {
					return err
				}
				if !ok {
					return wizard.ErrCanceled
				}
			}
			if err := o.cfg.Update(ch.apply); err != nil {
				return err
			}
		}
		if o.json {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"selection": ch, "changed": change && !preview, "dry_run": preview})
		}
		if preview {
			detail = "Preview: " + detail
		} else if !change {
			detail = "Already the default: " + args[0]
		}
		fmt.Fprintln(cmd.OutOrStdout(), detail)
		if o.dashboardStatus != nil {
			*o.dashboardStatus = "Default " + cmd.Parent().Name() + ": " + args[0]
		}
		return nil
	}}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "save without the interactive review")
	c.Flags().BoolVar(&preview, "dry-run", false, "preview the change without saving")
	return c
}
