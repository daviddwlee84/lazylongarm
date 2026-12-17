package cli

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/forward"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

type forwardEditFlags struct {
	name, worker, remote, path string
	local                      int
	form, noRestart            bool
}

// forwardEditResult is `forward edit --json`.
type forwardEditResult struct {
	Profile     config.Forward `json:"profile"`
	RenamedFrom string         `json:"renamed_from,omitempty"`
	Changed     bool           `json:"changed"`
	Restarted   bool           `json:"restarted"`
	URL         string         `json:"url"`
}

func forwardEditCommand(o *options) *cobra.Command {
	f := &forwardEditFlags{}
	c := &cobra.Command{
		Use:   "edit name",
		Short: "Rename or change a saved profile (restarts it when it runs)",
		Long: `Change a saved forward: its name, worker, port on the worker, local port or
URL path. Without flags (in a terminal), a form opens prefilled.

When the profile's forward runs and the worker, port or local port changes,
the old forward is stopped and the new one started after the usual checks
(--no-restart only saves). If the new one cannot start, the old one is
started again. A rename or a new path needs no restart.

To edit the whole config file instead: lazylongarm settings edit.`,
		Example: `  lazylongarm forward edit grafana --name metrics
  lazylongarm forward edit grafana --local 13000 --path /login
  lazylongarm forward edit grafana              # form`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.load(); err != nil {
				return err
			}
			p, ok := scopedForward(o.cfg, args[0])
			if !ok {
				return usage("no saved forward %q (see lazylongarm forward ls)", args[0])
			}
			old := *p
			fl := cmd.Flags()
			changed := false
			for _, n := range []string{"name", "worker", "remote", "local", "path"} {
				changed = changed || fl.Changed(n)
			}
			if f.form || !changed {
				if !o.interactive(cmd) {
					return usage("say what to change: --name, --worker, --remote, --local or --path")
				}
				return o.forwardEditForm(cmd, old, f)
			}
			next := old
			if fl.Changed("name") {
				next.Name = f.name
			}
			if fl.Changed("worker") {
				next.Worker = f.worker
			}
			if fl.Changed("remote") {
				next.Remote = f.remote
			}
			if fl.Changed("local") {
				if f.local < 0 || f.local > 65535 {
					return usage("--local %d must be 1-65535 (0 = the remote port)", f.local)
				}
				next.Local = f.local
			}
			if fl.Changed("path") {
				next.Path = f.path
			}
			next = normalizeForward(next)
			if config.Slug(next.Name) != next.Name {
				return usage("--name %q: use a slug such as %q", next.Name, config.Slug(next.Name))
			}
			_, err := o.applyForwardEdit(cmd, old, next, f.noRestart)
			return err
		},
	}
	fl := c.Flags()
	fl.StringVar(&f.name, "name", "", "new profile name")
	fl.StringVar(&f.worker, "worker", "", "new worker")
	fl.StringVar(&f.remote, "remote", "", "new [host:]port as seen from the worker")
	fl.IntVar(&f.local, "local", 0, "new local port (0 = the remote port)")
	fl.StringVar(&f.path, "path", "", "new URL path to open (empty = /)")
	fl.BoolVar(&f.form, "interactive", false, "open the form even with flags")
	fl.BoolVar(&f.noRestart, "no-restart", false, "only save; leave a running forward as it is")
	c.ValidArgsFunction = o.completeForwardNames
	return c
}

// normalizeForward drops a local port equal to the remote one, as --save does.
func normalizeForward(f config.Forward) config.Forward {
	if _, rp, err := config.SplitRemote(f.Remote); err == nil && rp == f.Local {
		f.Local = 0
	}
	return f
}

func tunnelChanged(a, b config.Forward) bool {
	return a.Worker != b.Worker || !forward.SameRemote(a.Remote, b.Remote) || a.LocalPort() != b.LocalPort() || a.Hub != b.Hub
}

// applyForwardEdit saves next in place of old and, when old runs and the
// tunnel changed, restarts it (stop, check, start; the old one comes back if
// the new one cannot start).
func (o *options) applyForwardEdit(cmd *cobra.Command, old, next config.Forward, noRestart bool) (forwardEditResult, error) {
	ctx := cmd.Context()
	errOut := cmd.ErrOrStderr()
	th := o.theme(errOut)
	res := forwardEditResult{Profile: next, URL: next.URL()}
	if next.Name != old.Name {
		res.RenamedFrom = old.Name
	}
	next.CreatedAt = old.CreatedAt
	if next == old {
		if o.json {
			return res, writeJSON(cmd.OutOrStdout(), res)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: nothing to change\n", old.Name)
		return res, nil
	}
	res.Changed = true
	// Is the old forward running? Only matters when the tunnel changes.
	var oldClient *longarm.Client
	wasUp := false
	if tunnelChanged(old, next) && !noRestart {
		var err error
		if oldClient, err = o.forwardClient(old.Hub); err != nil {
			return res, err
		}
		running, err := oldClient.Forwards(ctx)
		if err != nil {
			return res, err
		}
		for _, r := range running {
			wasUp = wasUp || (r.Local == old.LocalPort() && r.Worker == old.Worker && forward.SameRemote(r.Remote, old.Remote))
		}
	}
	if err := o.cfg.Update(func(c *config.Config) error {
		if err := checkForwardSnapshot(c, o.cfg, old.Name); err != nil {
			return err
		}
		if !c.ReplaceForward(old.Name, next) {
			return fmt.Errorf("no saved forward %q any more", old.Name)
		}
		return c.Validate()
	}); err != nil {
		return res, err
	}
	if res.RenamedFrom != "" && !o.json {
		fmt.Fprintf(errOut, "%s renamed %s -> %s\n", th.Mark("ok", "✓"), old.Name, next.Name)
	}
	if wasUp {
		if err := o.restartForward(cmd, oldClient, old, next); err != nil {
			if o.json {
				_ = writeJSON(cmd.OutOrStdout(), res)
			}
			return res, err
		}
		res.Restarted = true
	}
	if o.json {
		return res, writeJSON(cmd.OutOrStdout(), res)
	}
	fmt.Fprintf(errOut, "%s saved %s in %s\n", th.Mark("ok", "✓"), next.Name, o.cfg.Path())
	if res.Restarted {
		fmt.Fprintf(errOut, "  restarted: %s -> %s:%s\n", next.URL(), next.Worker, next.Remote)
	}
	fmt.Fprintln(cmd.OutOrStdout(), next.URL())
	return res, nil
}

func (o *options) restartForward(cmd *cobra.Command, oldClient *longarm.Client, old, next config.Forward) error {
	ctx := cmd.Context()
	errOut := cmd.ErrOrStderr()
	th := o.theme(errOut)
	if err := oldClient.ForwardStop(ctx, strconv.Itoa(old.LocalPort())); err != nil {
		return fmt.Errorf("saved, but stopping the old forward failed: %w", err)
	}
	// Config.Update reloads the whole file; keep the selected client.
	client := oldClient
	req := forward.Request{Worker: next.Worker, Remote: next.Remote, Local: next.LocalPort()}
	pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	p := forward.Preflight(pctx, forward.ClientDeps(client), req)
	cancel()
	if !o.json {
		fmt.Fprintf(errOut, "Forward %s -> %s:%s\n", p.URL, req.Worker, req.Remote)
		printChecks(errOut, th, p.Checks)
	}
	startErr := error(nil)
	if p.Blocked {
		startErr = errors.New("a check failed")
		for _, ch := range p.Checks {
			if ch.Status == "fail" {
				startErr = plan.WithFix(errors.New(ch.Detail), ch.Fix)
				break
			}
		}
	} else if !p.AlreadyUp {
		sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, startErr = client.ForwardStart(sctx, req.Worker, req.Remote, req.Local, "")
		cancel()
	}
	if startErr == nil {
		return nil
	}
	// Put the old one back so the edit does not leave the service unreachable.
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	_, rerr := oldClient.ForwardStart(sctx, old.Worker, old.Remote, old.LocalPort(), "")
	cancel()
	back := "the old forward runs again"
	if rerr != nil {
		back = "restarting the old forward also failed: " + rerr.Error()
	}
	return fmt.Errorf("saved %s, but the new forward did not start (%w); %s. Fix the profile (lazylongarm forward edit %s) or start it later (lazylongarm forward up %s)", next.Name, startErr, back, next.Name, next.Name)
}

func (o *options) forwardEditForm(cmd *cobra.Command, old config.Forward, f *forwardEditFlags) error {
	ctx := cmd.Context()
	in, out := cmd.InOrStdin(), cmd.OutOrStdout()
	workerField := wizard.Field{Key: "worker", Label: "Worker", Value: old.Worker, Required: true}
	if client, err := o.forwardClient(old.Hub); err == nil {
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		list, lerr := client.Workers(lctx)
		cancel()
		if lerr == nil {
			live := liveWorkers(list.Nodes)
			names := make([]string, 0, len(live)+1)
			for n := range live {
				names = append(names, n)
			}
			if _, ok := live[old.Worker]; !ok {
				names = append(names, old.Worker)
			}
			sort.Strings(names)
			for _, n := range names {
				label := n
				if node, ok := live[n]; ok {
					label = fmt.Sprintf("%s  (%s/%s)", n, node.OS, node.Arch)
				} else {
					label = n + "  (offline)"
				}
				workerField.Options = append(workerField.Options, wizard.Choice{Value: n, Label: label})
			}
			workerField.Kind = wizard.Select
		}
	}
	local := ""
	if old.Local > 0 {
		local = strconv.Itoa(old.Local)
	}
	fields := []wizard.Field{
		{Key: "name", Label: "Name", Value: old.Name, Required: true, Help: "profile name (a slug such as grafana)"},
		workerField,
		{Key: "remote", Label: "Port on worker", Value: old.Remote, Required: true, Help: "PORT (the worker's 127.0.0.1), or HOST:PORT as seen from the worker"},
		{Key: "local", Label: "Local port", Value: local, Help: "on this machine's 127.0.0.1; empty = the same number"},
		{Key: "path", Label: "URL path", Value: old.Path, Help: "optional: what to open, e.g. /login"},
	}
	for {
		values, err := wizard.EditDraft(ctx, wizard.Spec{Title: "Edit forward " + old.Name, Description: "A running forward is restarted when the worker or a port changes.", SubmitLabel: "Review", Fields: fields}, in, out)
		if err != nil {
			return err
		}
		for i := range fields {
			fields[i].Value = strings.TrimSpace(values[fields[i].Key])
		}
		next := old
		next.Name, next.Worker, next.Remote, next.Path = fields[0].Value, fields[1].Value, fields[2].Value, fields[4].Value
		next.Local = 0
		problem := ""
		if fields[3].Value != "" {
			p, perr := strconv.Atoi(fields[3].Value)
			if perr != nil || p < 1 || p > 65535 {
				problem = fmt.Sprintf("Local port %q must be 1-65535.", fields[3].Value)
			}
			next.Local = p
		}
		if _, _, rerr := config.SplitRemote(next.Remote); rerr != nil {
			problem = rerr.Error()
		}
		if config.Slug(next.Name) != next.Name {
			problem = fmt.Sprintf("Name %q: use a slug such as %q.", next.Name, config.Slug(next.Name))
		}
		next = normalizeForward(next)
		if problem == "" && next.Name != old.Name {
			if _, taken := o.cfg.ForwardByName(next.Name); taken {
				problem = fmt.Sprintf("A forward named %q already exists.", next.Name)
			}
		}
		if problem != "" {
			if _, cerr := wizard.Confirm(ctx, "Check the form", problem, in, out); cerr != nil {
				return cerr
			}
			continue
		}
		ok, err := wizard.ConfirmBack(ctx, "Review", forwardEditReview(old, next, f.noRestart), in, out)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		_, err = o.applyForwardEdit(cmd, old, next, f.noRestart)
		if err == nil && o.interactive(cmd) {
			return wizard.Pause(ctx, "Saved "+next.Name+": "+next.URL(), in, out)
		}
		return err
	}
}

func forwardEditReview(old, next config.Forward, noRestart bool) string {
	var b strings.Builder
	row := func(label, a, c string) {
		if a == c {
			fmt.Fprintf(&b, "  %-10s %s\n", label, a)
		} else {
			fmt.Fprintf(&b, "  %-10s %s -> %s\n", label, a, c)
		}
	}
	row("Name", old.Name, next.Name)
	row("Worker", old.Worker, next.Worker)
	row("Remote", old.Remote, next.Remote)
	row("Local", strconv.Itoa(old.LocalPort()), strconv.Itoa(next.LocalPort()))
	row("URL", old.URL(), next.URL())
	b.WriteString("\n")
	switch {
	case next == old:
		b.WriteString("Nothing changes.\n")
	case tunnelChanged(old, next) && !noRestart:
		b.WriteString("If it runs, it is stopped and started again with the checks; if the new one cannot start, the old one comes back.\n")
	default:
		b.WriteString("Only the profile changes; a running forward keeps running.\n")
	}
	return b.String()
}
