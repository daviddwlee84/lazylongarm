package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/flows"
	"github.com/daviddwlee84/lazylongarm/internal/forward"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

func forwardCommand(o *options) *cobra.Command {
	c := &cobra.Command{
		Use:   "forward",
		Short: "Forward worker ports to this machine: checked first, named profiles for long-lived services",
		Long: `Forward a port on a worker to this machine's 127.0.0.1 through Longarm
(longarm forward, hosted by the longarm daemon so it outlives the terminal).

Before starting, lazylongarm checks that the worker is online, that the local
port is free, and that something listens on the worker's port; afterwards it
reads the page title when the service speaks HTTP.

Ad-hoc forwards need no setup and live only until stopped (or the longarm
daemon restarts). Long-lived services can be saved as named profiles
([[forwards]] in the config): "forward up" reopens the selected hub's profiles.`,
		Example: `  lazylongarm forward start worker-1 3000                 # http://127.0.0.1:3000/
  lazylongarm forward start worker-1 3000 13000 --save grafana --open
  lazylongarm forward ls
  lazylongarm forward up                                  # every saved profile for this hub
  lazylongarm forward down grafana                        # or a local port, or --all
  lazylongarm forward edit grafana --name metrics          # rename; or --local, --path, …
  lazylongarm forward rm grafana`,
		Args: cobra.ArbitraryArgs,
		RunE: groupHelp,
	}
	c.AddCommand(forwardListCommand(o), forwardStartCommand(o), forwardUpCommand(o), forwardDownCommand(o), forwardEditCommand(o), forwardRemoveCommand(o), forwardOpenCommand(o))
	return c
}

// forwardClient is the Longarm client for a profile's hub ("" = default). A
// machine with Longarm but no hub in lazylongarm's config uses Longarm's own
// default config dir: forwarding needs no hub registration here.
func (o *options) forwardClient(hubID string) (*longarm.Client, error) {
	if err := o.load(); err != nil {
		return nil, err
	}
	if h, ok := o.cfg.Hub(hubID); ok {
		return &longarm.Client{ConfigDir: h.ConfigDir}, nil
	}
	if hubID != "" {
		return nil, usage("no hub %q in %s", hubID, o.cfg.Path())
	}
	return &longarm.Client{}, nil
}

// forwardRows lists profiles and running forwards for one hub's client.
func (o *options) forwardRows(ctx context.Context, client *longarm.Client) ([]forward.Row, error) {
	running, err := client.Forwards(ctx)
	rows := forward.Merge(o.cfg.ScopedForwards(), running, func(p int) bool { return forward.PortBusy("", p) })
	return rows, err
}

// ---- forward ls ----

func forwardListCommand(o *options) *cobra.Command {
	var hubID string
	c := &cobra.Command{
		Use: "ls", Short: "List saved profiles and running forwards", Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := o.forwardClient(hubID)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			rows, lerr := o.forwardRows(ctx, client)
			if o.json {
				out := map[string]any{"forwards": rows, "config": o.cfg.Path()}
				if lerr != nil {
					out["longarm_error"] = lerr.Error()
				}
				return writeJSON(cmd.OutOrStdout(), out)
			}
			if lerr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "! running forwards unknown: %v\n", firstLine(lerr.Error()))
			}
			if len(rows) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No forwards. Start one: lazylongarm forward start <worker> <port> [--save NAME]")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tSTATE\tWORKER\tREMOTE\tURL\tSINCE")
			for _, r := range rows {
				name := r.Name
				if name == "" {
					name = "-"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, r.State, r.Worker, r.Remote, r.URL, dash(r.Since))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			for _, r := range rows {
				if r.Note != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "! %s: %s\n", r.Label(), r.Note)
				}
			}
			return nil
		},
	}
	c.Flags().StringVar(&hubID, "hub", "", "hub id (default: the default hub)")
	return c
}

// ---- forward start ----

type forwardStartFlags struct {
	save, path, bind, hubID string
	open, dryRun, form      bool
}

func forwardStartCommand(o *options) *cobra.Command {
	f := &forwardStartFlags{}
	c := &cobra.Command{
		Use:   "start [worker] [[host:]port] [local-port]",
		Short: "Check and start a forward (ad-hoc, or saved with --save NAME)",
		Long: `Start a forward from 127.0.0.1:<local-port> (default: the same number) to
<port> on the worker's 127.0.0.1, or to host:port as seen from the worker.

Checks run first: the worker is online, the local port is free (a forward
already running for the same worker and port is left alone), and something
listens there (a warning only). Without arguments, or with --interactive, a
form asks for them and shows the checks before starting.

--save NAME also records it as a profile, so "forward up" can reopen it.`,
		Example: `  lazylongarm forward start worker-1 3000
  lazylongarm forward start worker-1 db.internal:5432 15432 --save db
  lazylongarm forward start worker-1 3000 --dry-run --json`,
		Args: cobra.MaximumNArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := forward.Request{Bind: f.bind}
			if len(args) > 0 {
				req.Worker = args[0]
			}
			if len(args) > 1 {
				req.Remote = args[1]
			}
			if len(args) > 2 {
				p, err := strconv.Atoi(args[2])
				if err != nil || p < 1 || p > 65535 {
					return usage("local port %q must be 1-65535", args[2])
				}
				req.Local = p
			}
			if f.save != "" && config.Slug(f.save) != f.save {
				return usage("--save %q: use a slug such as %q", f.save, config.Slug(f.save))
			}
			form := f.form || len(args) < 2
			if form && !o.interactive(cmd) {
				return usage("give the worker and its port: lazylongarm forward start <worker> <[host:]port> [local-port]")
			}
			client, err := o.forwardClient(f.hubID)
			if err != nil {
				return err
			}
			if form {
				return o.forwardStartForm(cmd, client, req, f)
			}
			_, err = o.startForward(cmd, client, req, f, nil)
			return err
		},
	}
	fl := c.Flags()
	fl.StringVar(&f.save, "save", "", "also save it as a named profile (reopened by `forward up`)")
	fl.StringVar(&f.path, "path", "", "with --save: URL path to open, e.g. /login")
	fl.StringVar(&f.bind, "bind", "", "local address to listen on (default 127.0.0.1; 0.0.0.0 exposes it to your network)")
	fl.BoolVar(&f.open, "open", false, "open the URL in the browser afterwards")
	fl.BoolVar(&f.dryRun, "dry-run", false, "run the checks and print the longarm command; start nothing")
	fl.BoolVar(&f.form, "interactive", false, "open the form prefilled from the arguments")
	fl.StringVar(&f.hubID, "hub", "", "hub id (default: the default hub)")
	return c
}

// forwardResult is `forward start --json`.
type forwardResult struct {
	Plan    forward.Plan      `json:"plan"`
	Started bool              `json:"started"`
	DryRun  bool              `json:"dry_run,omitempty"`
	URL     string            `json:"url"`
	HTTP    *forward.HTTPInfo `json:"http,omitempty"`
	Saved   string            `json:"saved,omitempty"`
}

func printChecks(w io.Writer, th cliTheme, checks []forward.Check) {
	for _, ch := range checks {
		mark := map[string]string{"ok": "✓", "warn": "!", "fail": "✗", "skip": "-"}[ch.Status]
		fmt.Fprintf(w, "  %s %-9s %s\n", th.Mark(ch.Status, mark), ch.ID, ch.Detail)
		if ch.Fix != "" && ch.Status != "ok" {
			fmt.Fprintf(w, "    %s\n", th.Mark("muted", ch.Fix))
		}
	}
}

// startForward runs the checks, starts the forward unless it already runs,
// probes HTTP and saves the profile. checked, when set, is a preflight the
// form already showed.
func (o *options) startForward(cmd *cobra.Command, client *longarm.Client, req forward.Request, f *forwardStartFlags, checked *forward.Plan) (forwardResult, error) {
	ctx := cmd.Context()
	errOut := cmd.ErrOrStderr()
	th := o.theme(errOut)
	if f.save != "" {
		if err := checkForwardOwner(o.cfg, f.save, req.LocalPort()); err != nil {
			return forwardResult{}, err
		}
	}
	p := forward.Plan{}
	if checked != nil {
		p = *checked
	} else {
		pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		stopCheck := o.waiting(cmd, "Checking port forward")
		p = forward.Preflight(pctx, forward.ClientDeps(client), req)
		stopCheck()
		cancel()
		if !o.json {
			fmt.Fprintf(errOut, "Forward %s -> %s:%s\n", p.URL, req.Worker, req.Remote)
			printChecks(errOut, th, p.Checks)
		}
	}
	res := forwardResult{Plan: p, URL: p.URL, DryRun: f.dryRun}
	if p.Blocked {
		if o.json {
			_ = writeJSON(cmd.OutOrStdout(), res)
		}
		for _, ch := range p.Checks {
			if ch.Status == "fail" {
				return res, plan.WithFix(errors.New(ch.Detail), ch.Fix)
			}
		}
		return res, errors.New("a check failed")
	}
	if f.dryRun {
		if o.json {
			return res, writeJSON(cmd.OutOrStdout(), res)
		}
		if p.AlreadyUp {
			fmt.Fprintln(cmd.OutOrStdout(), "Already running; nothing to start.")
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Would run: longarm %s\n", shellJoin(p.Args))
		}
		return res, nil
	}
	if !p.AlreadyUp {
		sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, err := client.ForwardStart(sctx, req.Worker, req.Remote, req.LocalPort(), req.Bind)
		cancel()
		if err != nil {
			if o.json {
				_ = writeJSON(cmd.OutOrStdout(), res)
			}
			return res, err
		}
		res.Started = true
	}
	path := f.path
	if f.save != "" {
		prof := config.Forward{Name: f.save, Worker: req.Worker, Remote: req.Remote, Path: path, Hub: selectedForwardHub(o.cfg), CreatedAt: time.Now().UTC().Format(time.RFC3339)}
		if req.Local > 0 {
			if _, rp, _ := config.SplitRemote(req.Remote); rp != req.Local {
				prof.Local = req.Local
			}
		}
		if err := o.cfg.Update(func(c *config.Config) error {
			if err := checkForwardSnapshot(c, o.cfg, f.save); err != nil {
				return err
			}
			if old, ok := c.ForwardByName(f.save); ok && path == "" {
				prof.Path = old.Path
			}
			c.UpsertForward(prof)
			return c.Validate()
		}); err != nil {
			return res, fmt.Errorf("the forward runs, but saving profile %s failed: %w", f.save, err)
		}
		res.Saved = f.save
		res.URL = prof.URL()
	} else if path != "" {
		res.URL = config.Forward{Remote: strconv.Itoa(req.LocalPort()), Path: path}.URL()
	}
	info := forward.Probe(ctx, res.URL)
	res.HTTP = &info
	if o.json {
		if f.open {
			_ = openBrowser(res.URL)
		}
		return res, writeJSON(cmd.OutOrStdout(), res)
	}
	verb := "Forwarding"
	if p.AlreadyUp {
		verb = "Already forwarding"
	}
	fmt.Fprintf(errOut, "%s %s %s\n", th.Mark("ok", "✓"), verb, th.Mark("muted", "("+info.String()+")"))
	if res.Saved != "" {
		fmt.Fprintf(errOut, "  saved as %s · reopen later: lazylongarm forward up %s\n", res.Saved, res.Saved)
	}
	fmt.Fprintf(errOut, "  stop: lazylongarm forward down %d\n", req.LocalPort())
	fmt.Fprintln(cmd.OutOrStdout(), res.URL)
	if f.open {
		if err := openBrowser(res.URL); err != nil {
			fmt.Fprintf(errOut, "! could not open a browser: %v\n", err)
		}
	}
	return res, nil
}

func (o *options) forwardStartForm(cmd *cobra.Command, client *longarm.Client, req forward.Request, f *forwardStartFlags) error {
	ctx := cmd.Context()
	in, out := cmd.InOrStdin(), cmd.OutOrStdout()
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	list, lerr := client.Workers(lctx)
	cancel()
	if lerr != nil {
		return fmt.Errorf("list workers: %w", lerr)
	}
	workers := liveWorkers(list.Nodes)
	names := make([]string, 0, len(workers))
	for name := range workers {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return errors.New("no online workers")
	}
	choices := make([]wizard.Choice, 0, len(names))
	for _, name := range names {
		n := workers[name]
		choices = append(choices, wizard.Choice{Value: name, Label: fmt.Sprintf("%s  (%s/%s)", name, n.OS, n.Arch)})
	}
	worker := req.Worker
	if _, ok := workers[worker]; !ok {
		if s := forward.Suggest(worker, list.Nodes); len(s) == 1 {
			worker = s[0]
		} else {
			worker = names[0]
		}
	}
	local := ""
	if req.Local > 0 {
		local = strconv.Itoa(req.Local)
	}
	fields := []wizard.Field{
		{Key: "worker", Label: "Worker", Kind: wizard.Select, Value: worker, Options: choices, Required: true},
		{Key: "remote", Label: "Port on worker", Value: req.Remote, Required: true, Help: "PORT (the worker's 127.0.0.1), or HOST:PORT as seen from the worker"},
		{Key: "local", Label: "Local port", Value: local, Help: "on this machine's 127.0.0.1; empty = the same number"},
		{Key: "name", Label: "Save as", Value: f.save, Help: "a profile name such as grafana, for long-lived services (`forward up` reopens them); empty = ad-hoc, not saved"},
		{Key: "path", Label: "URL path", Value: f.path, Help: "optional, for saved profiles: what to open, e.g. /login"},
	}
	for {
		values, err := wizard.EditDraft(ctx, wizard.Spec{Title: "Forward a worker port", Description: "The next screen shows the checks (worker online, local port free, something listening) before anything starts.", SubmitLabel: "Check", Fields: fields}, in, out)
		if err != nil {
			return err
		}
		for i := range fields {
			fields[i].Value = strings.TrimSpace(values[fields[i].Key])
		}
		r := forward.Request{Worker: fields[0].Value, Remote: fields[1].Value, Bind: req.Bind}
		ff := *f
		ff.save, ff.path = fields[3].Value, fields[4].Value
		problem := ""
		if fields[2].Value != "" {
			p, perr := strconv.Atoi(fields[2].Value)
			if perr != nil || p < 1 || p > 65535 {
				problem = fmt.Sprintf("Local port %q must be 1-65535.", fields[2].Value)
			}
			r.Local = p
		}
		if ff.save != "" && config.Slug(ff.save) != ff.save {
			problem = fmt.Sprintf("Profile name %q: use a slug such as %q.", ff.save, config.Slug(ff.save))
		}
		if problem != "" {
			if _, cerr := wizard.Confirm(ctx, "Check the form", problem, in, out); cerr != nil {
				return cerr
			}
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		stopCheck := o.waiting(cmd, "Checking port forward")
		p := forward.Preflight(pctx, forward.ClientDeps(client), r)
		stopCheck()
		cancel()
		review := forwardReview(p, r, ff)
		if p.Blocked {
			if _, cerr := wizard.Confirm(ctx, "Cannot start", review, in, out); cerr != nil {
				return cerr
			}
			continue
		}
		ok, err := wizard.ConfirmBack(ctx, "Review", review, in, out)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		_, err = o.startForward(cmd, client, r, &ff, &p)
		if err == nil && o.interactive(cmd) && !o.json {
			// In a dashboard handoff the output would vanish with the screen.
			return wizard.Pause(ctx, "Forward ready: "+forwardURL(r, ff), in, out)
		}
		return err
	}
}

func forwardURL(r forward.Request, f forwardStartFlags) string {
	return config.Forward{Remote: strconv.Itoa(r.LocalPort()), Path: f.path}.URL()
}

func forwardReview(p forward.Plan, r forward.Request, f forwardStartFlags) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Forward %s -> %s:%s\n\n", forwardURL(r, f), r.Worker, r.Remote)
	for _, ch := range p.Checks {
		mark := map[string]string{"ok": "✓", "warn": "!", "fail": "✗", "skip": "-"}[ch.Status]
		fmt.Fprintf(&b, "%s %s: %s\n", mark, ch.ID, ch.Detail)
		if ch.Fix != "" && ch.Status != "ok" {
			fmt.Fprintf(&b, "    %s\n", ch.Fix)
		}
	}
	switch {
	case p.AlreadyUp:
		b.WriteString("\nIt already runs; nothing to start.\n")
	default:
		fmt.Fprintf(&b, "\nThe exact command:\n\n  longarm %s\n", shellJoin(p.Args))
	}
	if f.save != "" {
		fmt.Fprintf(&b, "\nSaved as profile %q in the config; `lazylongarm forward up` reopens it.\n", f.save)
	} else {
		b.WriteString("\nAd-hoc: not saved; it runs until stopped or the longarm daemon restarts.\n")
	}
	return b.String()
}

// ---- forward up ----

func forwardUpCommand(o *options) *cobra.Command {
	var all, dryRun bool
	var hubID string
	var waitDaemon time.Duration
	c := &cobra.Command{
		Use:   "up [name...]",
		Short: "Start saved profiles of the selected hub; running ones are left alone",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.load(); err != nil {
				return err
			}
			// Pre-profile login services ran forward up --wait-daemon with no
			// hub. Never silently redirect those units when the default changes.
			if waitDaemon > 0 && hubID == "" && len(o.cfg.Hubs) > 1 {
				return usage("--wait-daemon with multiple hubs requires --hub; for an old login service, reinstall with lazylongarm daemon install --hub <id>")
			}
			profiles, err := o.pickForwards(args, all || len(args) == 0)
			if err != nil {
				return err
			}
			var restore []string
			if waitDaemon > 0 && !dryRun && len(args) == 0 {
				for _, v := range o.cfg.Companions.Orca {
					if v.Login && v.Hub == selectedForwardHub(o.cfg) && (hubID == "" || hubID == v.Hub) {
						restore = append(restore, v.Worker)
					}
				}
			}
			if len(profiles) == 0 && len(restore) == 0 {
				if waitDaemon > 0 {
					return nil // at login with nothing saved: not an error
				}
				return usage("no saved forwards; save one with: lazylongarm forward start <worker> <port> --save NAME")
			}
			client, err := o.forwardClient(hubID)
			if err != nil {
				return err
			}
			if waitDaemon > 0 && !dryRun {
				// Wait once for the selected hub's login service.
				stop := o.waiting(cmd, "Waiting for the client daemon")
				_, err := flows.WaitDaemon(cmd.Context(), client, waitDaemon)
				stop()
				if err != nil {
					return err
				}
			}
			type upResult struct {
				Name    string            `json:"name"`
				URL     string            `json:"url"`
				State   string            `json:"state"` // started | already-up | failed | would-start
				Error   string            `json:"error,omitempty"`
				Fix     string            `json:"fix,omitempty"`
				Checks  []forward.Check   `json:"checks"`
				HTTP    *forward.HTTPInfo `json:"http,omitempty"`
				Running bool              `json:"running"`
			}
			var results []upResult
			failed := 0
			th := o.theme(cmd.ErrOrStderr())
			for _, prof := range profiles {
				r := forward.Request{Name: prof.Name, Worker: prof.Worker, Remote: prof.Remote, Local: prof.LocalPort()}
				pctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
				stopCheck := o.waiting(cmd, "Checking port forward")
				p := forward.Preflight(pctx, forward.ClientDeps(client), r)
				stopCheck()
				cancel()
				res := upResult{Name: prof.Name, URL: prof.URL(), Checks: p.Checks}
				switch {
				case p.Blocked:
					res.State = "failed"
					for _, ch := range p.Checks {
						if ch.Status == "fail" {
							res.Error, res.Fix = ch.Detail, ch.Fix
							break
						}
					}
				case p.AlreadyUp:
					res.State, res.Running = "already-up", true
				case dryRun:
					res.State = "would-start"
				default:
					sctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
					_, err := client.ForwardStart(sctx, r.Worker, r.Remote, r.LocalPort(), "")
					cancel()
					if err != nil {
						res.State, res.Error = "failed", firstLine(err.Error())
					} else {
						res.State, res.Running = "started", true
					}
				}
				if res.Running {
					info := forward.Probe(cmd.Context(), res.URL)
					res.HTTP = &info
				}
				if res.State == "failed" {
					failed++
				}
				results = append(results, res)
				if !o.json {
					mark := map[string]string{"started": th.Mark("ok", "✓"), "already-up": th.Mark("ok", "="), "would-start": th.Mark("info", "~"), "failed": th.Mark("fail", "✗")}[res.State]
					line := fmt.Sprintf("%s %-14s %-11s %s", mark, prof.Name, res.State, res.URL)
					if res.HTTP != nil {
						line += "  " + th.Mark("muted", res.HTTP.String())
					}
					fmt.Fprintln(cmd.OutOrStdout(), line)
					for _, ch := range p.Checks {
						if ch.Status == "warn" || ch.Status == "fail" {
							fmt.Fprintf(cmd.OutOrStdout(), "    %s %s\n", th.Mark(ch.Status, ch.Status+":"), ch.Detail)
						}
					}
					if res.Error != "" && !p.Blocked {
						fmt.Fprintf(cmd.OutOrStdout(), "    %s\n", res.Error)
					}
				}
			}
			if o.json {
				if err := writeJSON(cmd.OutOrStdout(), map[string]any{"forwards": results}); err != nil {
					return err
				}
			}
			var failures []error
			if failed > 0 {
				failures = append(failures, fmt.Errorf("%s did not start", plural(failed, "forward")))
			}
			for _, worker := range restore {
				child := *o
				child.json = false
				run := &cobra.Command{}
				run.SetContext(cmd.Context())
				run.SetOut(cmd.ErrOrStderr())
				run.SetErr(cmd.ErrOrStderr())
				if err := child.runOrca(run, "up", []string{worker}, &orcaOptions{applyOptions: applyOptions{yes: true}}); err != nil {
					failures = append(failures, fmt.Errorf("restore Orca %s: %w", worker, err))
				}
			}
			return errors.Join(failures...)
		},
	}
	c.Flags().BoolVar(&all, "all", false, "every saved profile of this hub (the default without names)")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "run the checks only")
	c.Flags().StringVar(&hubID, "hub", "", "only the profiles of this hub")
	c.Flags().DurationVar(&waitDaemon, "wait-daemon", 0, "first wait up to this long for the client daemon (the login service uses 2m)")
	c.ValidArgsFunction = o.completeForwardNames
	return c
}

func selectedForwardHub(c *config.Config) string {
	if h, ok := c.Hub(""); ok {
		return h.ID
	}
	return ""
}

func scopedForward(c *config.Config, name string) (*config.Forward, bool) {
	f, ok := c.ForwardByName(name)
	if !ok || !c.InScope(f.Hub) {
		return nil, false
	}
	return f, true
}

// Profile names and local ports are unique across the entire file. Check both
// before starting a listener so a foreign profile cannot be overwritten.
func checkForwardOwner(c *config.Config, name string, port int) error {
	if f, exists := c.ForwardByName(name); exists && !c.InScope(f.Hub) {
		return usage("forward %q belongs to another hub; choose a different name", name)
	}
	for _, f := range c.Forwards {
		if f.Name != name && f.LocalPort() == port {
			return usage("local port %d is reserved by another saved forward", port)
		}
	}
	return nil
}

// Update holds the config lock but reads a fresh, unscoped document. A
// concurrent edit may have reassigned a name (or the implicit default).
func checkForwardSnapshot(fresh, before *config.Config, name string) error {
	old, had := before.ForwardByName(name)
	now, has := fresh.ForwardByName(name)
	if had != has || (had && (*old != *now || (old.Hub == "" && before.DefaultID() != fresh.DefaultID()))) {
		return fmt.Errorf("forward %q changed: %w", name, config.ErrConflict)
	}
	return nil
}

// pickForwards resolves profile names within the selected hub.
func (o *options) pickForwards(names []string, all bool) ([]config.Forward, error) {
	if all {
		return o.cfg.ScopedForwards(), nil
	}
	var out []config.Forward
	for _, n := range names {
		f, ok := scopedForward(o.cfg, n)
		if !ok {
			return nil, usage("no saved forward %q (lazylongarm forward ls lists them)", n)
		}
		out = append(out, *f)
	}
	return out, nil
}

// ---- forward down ----

func forwardDownCommand(o *options) *cobra.Command {
	var all bool
	var hubID string
	c := &cobra.Command{
		Use:   "down [name|local-port...]",
		Short: "Stop forwards by profile name or local port (profiles stay saved)",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !all && len(args) == 0 {
				return usage("name a profile or a local port, or pass --all")
			}
			if all && len(args) > 0 {
				return usage("--all takes no names")
			}
			client, err := o.forwardClient(hubID)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if all {
				if err := client.ForwardStop(ctx, "all"); err != nil {
					return err
				}
				if o.json {
					return writeJSON(cmd.OutOrStdout(), map[string]any{"stopped": "all"})
				}
				fmt.Fprintln(cmd.OutOrStdout(), "stopped every forward")
				return nil
			}
			running, err := client.Forwards(ctx)
			if err != nil {
				return err
			}
			var stopped []int
			for _, a := range args {
				port, err := o.forwardPort(a)
				if err != nil {
					return err
				}
				found := false
				for _, f := range running {
					found = found || f.Local == port
				}
				if !found {
					if !o.json {
						fmt.Fprintf(cmd.OutOrStdout(), "%s: not running\n", a)
					}
					continue
				}
				if err := client.ForwardStop(ctx, strconv.Itoa(port)); err != nil {
					return err
				}
				stopped = append(stopped, port)
				if !o.json {
					fmt.Fprintf(cmd.OutOrStdout(), "stopped %s (127.0.0.1:%d)\n", a, port)
				}
			}
			if o.json {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"stopped": stopped})
			}
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "stop every forward of the selected client, ad-hoc ones too")
	c.Flags().StringVar(&hubID, "hub", "", "hub id (default: the default hub)")
	c.ValidArgsFunction = o.completeForwardNames
	return c
}

// forwardPort resolves a profile name or a local port number.
func (o *options) forwardPort(arg string) (int, error) {
	if err := o.load(); err != nil {
		return 0, err
	}
	if f, ok := o.cfg.ForwardByName(arg); ok {
		if !o.cfg.InScope(f.Hub) {
			return 0, usage("forward %q belongs to another hub", arg)
		}
		return f.LocalPort(), nil
	}
	p, err := strconv.Atoi(arg)
	if err != nil || p < 1 || p > 65535 {
		return 0, usage("%q is neither a saved forward nor a local port", arg)
	}
	return p, nil
}

// ---- forward rm ----

func forwardRemoveCommand(o *options) *cobra.Command {
	var keep bool
	c := &cobra.Command{
		Use:   "rm name...",
		Short: "Delete saved profiles (and stop them, unless --keep-running)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.load(); err != nil {
				return err
			}
			profiles, err := o.pickForwards(args, false)
			if err != nil {
				return err
			}
			var stopped []string
			if !keep {
				for _, p := range profiles {
					client, err := o.forwardClient(p.Hub)
					if err != nil {
						return err
					}
					running, err := client.Forwards(cmd.Context())
					if err != nil {
						return err
					}
					for _, f := range running {
						if f.Local == p.LocalPort() && f.Worker == p.Worker && forward.SameRemote(f.Remote, p.Remote) {
							if err := client.ForwardStop(cmd.Context(), strconv.Itoa(f.Local)); err != nil {
								return err
							}
							stopped = append(stopped, p.Name)
						}
					}
				}
			}
			if err := o.cfg.Update(func(c *config.Config) error {
				for _, n := range args {
					if err := checkForwardSnapshot(c, o.cfg, n); err != nil {
						return err
					}
					c.RemoveForward(n)
				}
				return nil
			}); err != nil {
				return err
			}
			if o.json {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"removed": args, "stopped": stopped})
			}
			for _, n := range args {
				note := ""
				if contains(stopped, n) {
					note = " (stopped)"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "removed %s%s\n", n, note)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&keep, "keep-running", false, "only forget the profile; a running forward keeps running (ad-hoc)")
	c.ValidArgsFunction = o.completeForwardNames
	return c
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---- forward open ----

func forwardOpenCommand(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "open name|local-port",
		Short: "Open a forward's URL in the browser",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.load(); err != nil {
				return err
			}
			u := ""
			if f, ok := scopedForward(o.cfg, args[0]); ok {
				u = f.URL()
			} else {
				p, err := o.forwardPort(args[0])
				if err != nil {
					return err
				}
				u = config.Forward{Remote: strconv.Itoa(p)}.URL()
			}
			fmt.Fprintln(cmd.OutOrStdout(), u)
			if o.json {
				return nil
			}
			return openBrowser(u)
		},
		ValidArgsFunction: o.completeForwardNames,
	}
}

func (o *options) completeForwardNames(cmd *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
	cfg := o.completionConfig()
	if cfg == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	view := *cfg
	if id, _ := cmd.Flags().GetString("hub"); id != "" {
		view.ActiveHub = id
	} else if view.ActiveHub == "" {
		view.ActiveHub = os.Getenv("LAZYLONGARM_HUB")
	}
	var pairs [][2]string
	for _, f := range view.ScopedForwards() {
		pairs = append(pairs, [2]string{f.Name, fmt.Sprintf("%s:%s -> :%d", f.Worker, f.Remote, f.LocalPort())})
	}
	return candidates(args, pairs), cobra.ShellCompDirectiveNoFileComp
}

// cliTheme paints short status words for CLI output.
type cliTheme struct{ t theme.Theme }

// Mark renders s in the color of status (ok, warn, fail, info, muted, skip).
func (c cliTheme) Mark(status, s string) string { return c.t.Status(status).Render(s) }

func (o *options) theme(w io.Writer) cliTheme { return cliTheme{theme.New(o.colorEnabled(w), true)} }
