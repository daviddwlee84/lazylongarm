package cli

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/orca"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

type orcaOptions struct {
	applyOptions
	all, login                            bool
	name, session, kind, resources, cache string
	port                                  int
}

func orcaCommand(o *options) *cobra.Command {
	root := &cobra.Command{Use: "orca", Short: "Manage paired Orca servers over Longarm", RunE: groupHelp}
	for _, op := range []string{"setup", "adopt", "status", "doctor", "up", "down", "remove"} {
		f := &orcaOptions{}
		c := &cobra.Command{Use: op + " [worker]", Short: map[string]string{
			"setup":  "Deploy if missing, start, forward and pair a server",
			"adopt":  "Register a verified existing orca-server without changing it",
			"status": "Show session, forward, pairing and authenticated readiness",
			"doctor": "Diagnose a worker or a managed server",
			"up":     "Restore sessions and forwards without rotating pairings",
			"down":   "Stop a managed session and its forward",
			"remove": "Forget a registration after stopping owned services; retain remote data and pairing",
		}[op], Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			return o.runOrca(cmd, op, args, f)
		}}
		fl := c.Flags()
		if op != "status" && op != "doctor" {
			f.bind(c)
		}
		if op == "up" || op == "down" {
			fl.BoolVar(&f.all, "all", false, "all registrations in this profile")
		}
		if op == "setup" || op == "adopt" || op == "doctor" {
			fl.StringVar(&f.name, "name", "", "local Orca environment name")
			fl.IntVar(&f.port, "port", 0, "same loopback port on both computers")
			fl.StringVar(&f.session, "session", "", "Longarm session name")
			fl.StringVar(&f.kind, "runtime", "", "auto, system, bundle or legacy")
		}
		if op == "setup" || op == "adopt" {
			fl.BoolVar(&f.login, "login", false, "restore with the daemon's forward-up login service")
		}
		if op == "setup" {
			fl.StringVar(&f.resources, "resources", "", "Orca Desktop resources directory")
			fl.StringVar(&f.cache, "artifacts", "", "Orca Desktop orcad-artifacts directory")
		}
		root.AddCommand(c)
	}
	root.AddCommand(&cobra.Command{Use: "manage worker", Short: "Choose an Orca operation interactively", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		choices := []wizard.Choice{}
		for _, sub := range root.Commands() {
			if sub.Name() != "manage" && sub.Name() != "help" {
				choices = append(choices, wizard.Choice{Value: sub.Name(), Label: sub.Name() + " · " + sub.Short})
			}
		}
		op, err := wizard.Choose(cmd.Context(), "Orca · "+args[0], choices, cmd.InOrStdin(), cmd.OutOrStdout())
		if err != nil {
			return err
		}
		f := &orcaOptions{}
		if op == "adopt" {
			fields, err := wizard.Edit(cmd.Context(), wizard.Spec{Title: "Existing Orca server", Fields: []wizard.Field{
				{Key: "name", Label: "Environment name", Required: true}, {Key: "port", Label: "Loopback port", Required: true}, {Key: "session", Label: "Session", Value: "orca-server", Required: true},
			}}, cmd.InOrStdin(), cmd.OutOrStdout())
			if err != nil {
				return err
			}
			f.name, f.session = fields["name"], fields["session"]
			f.port, err = strconv.Atoi(fields["port"])
			if err != nil {
				return usage("invalid port")
			}
		}
		return o.runOrca(cmd, op, args, f)
	}})
	return root
}

func (o *options) runOrca(cmd *cobra.Command, op string, args []string, f *orcaOptions) error {
	if e := o.load(); e != nil {
		return e
	}
	h, ok := o.cfg.Hub("")
	if !ok {
		return usage("register a client with lazylongarm profile add first")
	}
	client, e := o.forwardClient(h.ID)
	if e != nil {
		return e
	}
	if len(args) == 0 && op != "status" && !f.all || len(args) > 0 && f.all {
		return usage("select one worker or use --all with up/down")
	}
	var items []config.OrcaServer
	for _, v := range o.cfg.Companions.Orca {
		if v.Hub == h.ID && (len(args) == 0 || v.Worker == args[0]) {
			items = append(items, v)
		}
	}
	existing := len(items) > 0
	if !existing && len(args) > 0 {
		if op != "setup" && op != "adopt" && op != "doctor" {
			return usage("no managed Orca server for this worker")
		}
		worker := args[0]
		hash := fnv.New32a()
		hash.Write([]byte(h.ID + "/" + worker))
		n := hash.Sum32()
		s := config.OrcaServer{Hub: h.ID, Worker: worker, Port: f.port, Name: f.name, Session: f.session, Runtime: f.kind, Login: f.login, Adopted: op == "adopt"}
		if s.Name == "" {
			s.Name = worker
		}
		if s.Adopted {
			if s.Port == 0 {
				return usage("adopt requires the existing --port and matching --name")
			}
			if s.Session == "" {
				s.Session = "orca-server"
			}
			if s.Runtime == "" {
				s.Runtime = "legacy"
			}
		}
		if s.Session == "" {
			s.Session = fmt.Sprintf("orca-%08x", n)
		}
		if s.Port == 0 {
			s.Port = 17000 + int(n%20000)
		}
		if s.Runtime == "" {
			s.Runtime = "auto"
		}
		if op == "setup" && s.Runtime == "legacy" {
			return usage("use adopt for legacy services")
		}
		for _, v := range o.cfg.Forwards {
			if v.LocalPort() == s.Port {
				return usage("port reserved by a saved forward")
			}
		}
		if err := s.Validate(); err != nil {
			return usage("%v", err)
		}
		for _, v := range o.cfg.Companions.Orca {
			if v.Port == s.Port || v.Name == s.Name {
				return usage("Orca name or port already registered; specify --name and --port")
			}
		}
		items = append(items, s)
	}
	if len(items) == 0 && op != "status" {
		return usage("no Orca registrations on the selected profile")
	}
	p := &plan.Plan{Kind: "orca-" + op, Key: h.ID, Title: "Orca " + op + " • " + h.ProfileName()}
	var batches []plan.Plan
	reports := []orca.Report{}
	for _, item := range items {
		if existing && (f.name != "" && item.Name != f.name || f.port != 0 && item.Port != f.port || f.kind != "" && item.Runtime != f.kind || f.session != "" && f.session != item.Session) {
			return usage("flags conflict with saved registration")
		}
		if cmd.Flags().Changed("login") {
			item.Login = f.login
		}
		s := &orca.Server{OrcaServer: item, Client: client, Artifacts: f.cache, Resources: f.resources}
		if op == "status" || op == "doctor" {
			r := s.Inspect(cmd.Context())
			reports = append(reports, r)
			if !o.json {
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s %s session=%t forward=%t paired=%t ready=%t %s\n", r.Worker, r.Platform, r.Runtime, r.Version, r.Session, r.Forward, r.Paired, r.Ready, r.Problem)
			}
			continue
		}
		if op == "setup" && s.Adopted {
			return usage("already adopted; use up")
		}
		if op == "adopt" && existing && !s.Adopted {
			return usage("already managed; use up")
		}
		if op == "down" && s.Adopted && f.all {
			p.Warnings = append(p.Warnings, "Skipping externally owned "+item.Worker)
			continue
		}
		if op == "down" && s.Adopted {
			return usage("cannot stop adopted services")
		}
		if !existing && op != "adopt" {
			if err := s.Resolve(cmd.Context()); err != nil {
				return err
			}
		}
		if f.dryRun && op == "adopt" {
			if r := s.Inspect(cmd.Context()); !r.Ready {
				return errors.New(r.Problem)
			}
		}
		start := len(p.Steps)
		p.Key += "-" + item.Worker
		p.Summary = append(p.Summary, [2]string{item.Worker, fmt.Sprintf("%s • %s • 127.0.0.1:%d • %s • login=%t", item.Name, item.Session, item.Port, item.Runtime, item.Login)})
		step := func(id, title string, fn func(context.Context) error) {
			p.Steps = append(p.Steps, plan.Step{ID: item.Worker + "-" + id, Title: item.Worker + " • " + title, Idempotent: true, ReadOnly: id == "identity" || id == "verify" || id == "probe" || id == "check" || id == "preflight", Actions: []plan.Action{{Where: item.Worker, Display: title}}, Apply: func(ctx context.Context, _ *plan.Env) error { return fn(ctx) }})
		}
		save := func(ctx context.Context) error {
			return o.cfg.Update(func(cfg *config.Config) error {
				for i, v := range cfg.Companions.Orca {
					if v.Hub == s.Hub && v.Worker == s.Worker {
						if v.WorkerID != s.WorkerID || v.Name != s.Name || v.Port != s.Port || v.Session != s.Session || v.Adopted != s.Adopted {
							return errors.New("registration changed; review again")
						}
						if op == "remove" {
							cfg.Companions.Orca = append(cfg.Companions.Orca[:i], cfg.Companions.Orca[i+1:]...)
						} else {
							cfg.Companions.Orca[i] = s.OrcaServer
						}
						return nil
					}
				}
				if op == "remove" {
					return nil
				}
				if existing {
					return errors.New("registration removed concurrently")
				}
				cfg.Companions.Orca = append(cfg.Companions.Orca, s.OrcaServer)
				return nil
			})
		}
		if op != "remove" || !s.Adopted {
			step("identity", "Check Longarm profile and worker ID", s.Resolve)
		}
		switch op {
		case "adopt":
			step("check", "Verify existing session, loopback forward and pairing", func(ctx context.Context) error {
				r := s.Inspect(ctx)
				if !r.Ready {
					return errors.New(r.Problem)
				}
				return nil
			})
			step("save", "Record external ownership", save)
		case "setup", "up":
			if op == "setup" {
				step("preflight", "Check conflicting sessions, ports and environment names", func(ctx context.Context) error { return s.Preflight(ctx, existing) })
				step("deploy", "Reuse CLI or deploy a verified server in private storage", s.Deploy)
				step("save", "Save profile for retry", save)
			} else {
				step("probe", "Verify installed runtime", s.Probe)
			}
			step("session", "Start or reuse foreground session", s.Start)
			step("forward", "Ensure loopback forward and wait for HTTP", s.Forward)
			if op == "setup" {
				step("pair", "Pair via private stdin and verify project access", s.Pair)
				step("record", "Record environment ID", save)
			} else {
				step("verify", "Verify authenticated project list", func(ctx context.Context) error {
					r := s.Inspect(ctx)
					if !r.Ready {
						return errors.New(r.Problem)
					}
					return nil
				})
			}
		case "remove", "down":
			if !s.Adopted {
				step("stop", "Stop owned forward and session", s.Down)
			}
			if op == "remove" {
				step("forget", "Forget registration; keep data and pairing", save)
			}
		}
		batches = append(batches, plan.Plan{Kind: p.Kind, Key: h.ID + "-" + item.Worker, Title: p.Title + " • " + item.Worker, Summary: p.Summary[len(p.Summary)-1:], Steps: p.Steps[start:]})
	}
	if op == "status" || op == "doctor" {
		if o.json {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"servers": reports})
		}
		return nil
	}
	if len(items) > 1 {
		p.Key = h.ID + "-all-" + strconv.Itoa(len(items))
	}
	if len(batches) < 2 || f.dryRun {
		return o.runLocalPlan(cmd, p, f.applyOptions, "No changes")
	}
	// Review once, then keep retries and failures independent per worker.
	if err := o.review(cmd, p, f.applyOptions); err != nil {
		return err
	}
	var results []plan.Result
	var failures []error
	for i := range batches {
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		rs, err := o.apply(cmd, &batches[i], plan.NewEnv(), f.applyOptions)
		results = append(results, rs...)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", batches[i].Summary[0][0], err))
			if errors.Is(err, context.Canceled) || errors.Is(err, wizard.ErrCanceled) {
				break
			}
		}
	}
	if o.json {
		if err := writeJSON(cmd.OutOrStdout(), map[string]any{"plan": p.Digest(), "results": results}); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}
