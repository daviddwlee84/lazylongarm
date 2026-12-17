package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/flows"
	"github.com/daviddwlee84/lazylongarm/internal/loginsvc"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

// lookPath finds a binary on PATH (tests swap it).
var lookPath = exec.LookPath

// newLoginService builds the loginsvc.Service for a hub (tests swap it).
var newLoginService = func(suffix string) loginsvc.Service { return loginsvc.Service{Suffix: suffix} }

// daemonTarget resolves which client daemon a command means: the hub's
// LONGARM_CONFIG_DIR (its units carry the hub id) or Longarm's default.
func (o *options) daemonTarget(hubID string) (*config.Hub, *longarm.Client, loginsvc.Service, error) {
	if err := o.load(); err != nil {
		return nil, nil, loginsvc.Service{}, err
	}
	h, ok := o.cfg.Hub(hubID)
	if !ok && hubID != "" {
		return nil, nil, loginsvc.Service{}, usage("no hub %q in %s", hubID, o.cfg.Path())
	}
	if !ok {
		return nil, &longarm.Client{}, newLoginService(""), nil
	}
	return h, &longarm.Client{ConfigDir: h.ConfigDir}, o.daemonService(h), nil
}

// daemonService is the login service of hub h's client daemon.
func (o *options) daemonService(h *config.Hub) loginsvc.Service {
	if h == nil || h.ConfigDir == "" {
		return newLoginService("")
	}
	// A legacy install for ~/.config/longarm used the unqualified name.
	// Resolving that path explicitly in a multi-hub config must not orphan it.
	named := newLoginService(h.ID)
	if home, err := os.UserHomeDir(); err == nil && h.ConfigDir == filepath.Join(home, ".config", "longarm") && !named.Installed() {
		if legacy := newLoginService(""); legacy.Installed() {
			return legacy
		}
	}
	return named
}

func daemonCommand(o *options) *cobra.Command {
	c := &cobra.Command{
		Use:   "daemon",
		Short: "Keep this machine's Longarm client daemon running: status, login service, restart",
		Long: `The Longarm client daemon (longarm daemon) hosts port forwards and relays
hub events. Longarm starts it on demand and nothing starts it again after a
reboot. "daemon install" makes it a per-user login service (launchd
LaunchAgent on macOS, systemd user unit on Linux) and reopens the saved
[[forwards]] profiles of the selected hub at login.`,
		Example: `  lazylongarm daemon status
  lazylongarm daemon install --dry-run
  lazylongarm daemon install            # daemon + forward up at login
  lazylongarm daemon restart
  lazylongarm daemon uninstall`,
		Args: cobra.ArbitraryArgs,
		RunE: groupHelp,
	}
	c.AddCommand(daemonStatusCommand(o), daemonInstallCommand(o), daemonUninstallCommand(o), daemonRestartCommand(o))
	return c
}

type daemonReport struct {
	Daemon  longarm.DaemonState `json:"daemon"`
	Service loginsvc.State      `json:"service"`
	Foreign []string            `json:"foreign_units,omitempty"`
	Error   string              `json:"error,omitempty"`
}

func readDaemon(ctx context.Context, client *longarm.Client, svc loginsvc.Service) daemonReport {
	var r daemonReport
	if ds, err := client.DaemonStatus(ctx); err != nil {
		r.Error = firstLine(err.Error())
	} else {
		r.Daemon = ds
	}
	r.Service = svc.Status(ctx)
	r.Foreign = svc.Foreign()
	return r
}

// line is the one-line summary `status` and `daemon status` print.
func (r daemonReport) line() string {
	var b strings.Builder
	switch {
	case r.Error != "":
		b.WriteString("unknown (" + r.Error + ")")
	case r.Daemon.Running:
		fmt.Fprintf(&b, "running, pid %d", r.Daemon.PID)
		if r.Daemon.Hub.Address != "" {
			b.WriteString(map[bool]string{true: ", hub connected", false: ", hub not connected"}[r.Daemon.Hub.Connected])
		}
	default:
		b.WriteString("not running")
	}
	switch {
	case r.Service.Manager == "":
		b.WriteString("; no login service on this OS")
	case r.Service.Installed && r.Service.Loaded:
		b.WriteString("; login service " + r.Service.Name)
		if r.Service.Forwards {
			b.WriteString(" (+ forward up)")
		}
	case r.Service.Installed:
		b.WriteString("; login service installed but not loaded")
	case len(r.Foreign) > 0:
		b.WriteString("; started by another login service (" + strings.Join(r.Foreign, ", ") + ")")
	default:
		b.WriteString("; no login service — `lazylongarm daemon install` keeps it running across reboots")
	}
	return b.String()
}

func daemonStatusCommand(o *options) *cobra.Command {
	var hubID string
	c := &cobra.Command{
		Use: "status", Short: "Show the client daemon and its login service", Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, client, svc, err := o.daemonTarget(hubID)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			r := readDaemon(ctx, client, svc)
			if o.json {
				return writeJSON(cmd.OutOrStdout(), r)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "daemon   %s\n", r.line())
			if r.Daemon.Running {
				fmt.Fprintf(w, "         identity %s, since %s, longarm %s\n", dash(r.Daemon.Identity), dash(r.Daemon.StartedAt), dash(r.Daemon.Version))
			}
			if r.Service.Path != "" {
				fmt.Fprintf(w, "unit     %s%s\n", r.Service.Path, map[bool]string{true: "", false: " (absent)"}[r.Service.Installed])
			}
			return nil
		},
	}
	c.Flags().StringVar(&hubID, "hub", "", "hub id (default: the default hub)")
	return c
}

func daemonInstallCommand(o *options) *cobra.Command {
	var hubID string
	var noForwards bool
	var ao applyOptions
	c := &cobra.Command{
		Use:   "install",
		Short: "Run the client daemon as a login service and reopen saved forwards at login",
		Long: `Writes and loads a per-user login service for ` + "`longarm daemon run`" + `
(macOS: ~/Library/LaunchAgents, Linux: ~/.config/systemd/user) that starts at
login and again whenever the daemon exits, plus a one-shot unit that runs
` + "`lazylongarm forward up`" + ` once the daemon is up (skip it with --no-forwards).
A daemon started by hand is stopped first; another login service that runs
` + "`longarm daemon run`" + ` is retired (its file renamed to *.disabled-by-lazylongarm).
Running it again rewrites the units (after a lazylongarm or longarm move).`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			h, client, svc, err := o.daemonTarget(hubID)
			if err != nil {
				return err
			}
			spec, err := o.daemonSpec(h, client, !noForwards)
			if err != nil {
				return err
			}
			req := flows.DaemonServiceRequest{Service: svc, Spec: spec}
			if h != nil {
				req.HubID = h.ID
			}
			if len(o.cfg.Hubs) > 1 && len(svc.Foreign()) > 0 {
				return usage("another login service runs longarm daemon; check its hub before installing (cannot safely retire it with multiple hubs)")
			}
			if u, err := user.Current(); err == nil {
				req.User = u.Username
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			p, err := flows.BuildDaemonInstall(ctx, req, client)
			cancel()
			if errors.Is(err, loginsvc.ErrUnsupported) {
				return usage("%v", err)
			}
			if err != nil {
				return err
			}
			return o.runPlan(cmd, p, ao)
		},
	}
	c.Flags().StringVar(&hubID, "hub", "", "hub id (default: the default hub)")
	c.Flags().BoolVar(&noForwards, "no-forwards", false, "install the daemon only, not `forward up` at login")
	ao.bind(c)
	return c
}

// runPlan is dry-run / review / apply for a plan with no follow-up.
func (o *options) runPlan(cmd *cobra.Command, p *plan.Plan, ao applyOptions) error {
	if ao.dryRun {
		return o.printPlan(cmd, p)
	}
	if err := o.review(cmd, p, ao); err != nil {
		if errors.Is(err, errBack) {
			return wizard.ErrCanceled
		}
		return err
	}
	env := plan.NewEnv()
	results, err := o.apply(cmd, p, env, ao)
	if o.json {
		_ = writeJSON(cmd.OutOrStdout(), map[string]any{"plan": p.Digest(), "results": results})
	}
	return err
}

// daemonSpec resolves absolute binary paths for the units.
func (o *options) daemonSpec(h *config.Hub, client *longarm.Client, forwards bool) (loginsvc.Spec, error) {
	bin, err := longarm.Find()
	if client.Bin != "" {
		bin, err = client.Bin, nil
	}
	if err != nil {
		return loginsvc.Spec{}, err
	}
	if abs, err := filepath.Abs(bin); err == nil {
		bin = abs
	}
	spec := loginsvc.Spec{Longarm: bin, Forwards: forwards}
	// Pin the config file the forward-up unit reads only when it exists: a
	// --config that names a missing file is an error, and a missing default
	// one is just no saved profiles (an explicit missing --config never gets
	// here: loading it already failed).
	if p := o.cfg.Path(); p != "" {
		if _, err := os.Stat(p); err == nil {
			spec.AppConfig = p
		}
	}
	if h != nil {
		spec.ConfigDir = h.ConfigDir
		// Even today's default may be a different hub at next login.
		spec.HubID = h.ID
	}
	if forwards {
		self, err := selfPath()
		if err != nil {
			return spec, fmt.Errorf("locate lazylongarm for the forward-up unit: %w (or pass --no-forwards)", err)
		}
		spec.Lazylongarm = self
	}
	return spec, nil
}

// selfPath is this binary's path, preferring a stable symlink on PATH (a
// Homebrew bin/ link) over the versioned path it resolves to, so an upgrade
// does not break the unit.
func selfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		real = exe
	}
	if onPath, err := lookPath("lazylongarm"); err == nil {
		if r, err := filepath.EvalSymlinks(onPath); err == nil && r == real {
			if abs, err := filepath.Abs(onPath); err == nil {
				return abs, nil
			}
		}
	}
	return exe, nil
}

func daemonUninstallCommand(o *options) *cobra.Command {
	var hubID string
	c := &cobra.Command{
		Use: "uninstall", Short: "Stop and remove the login service (saved forward profiles stay)", Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, svc, err := o.daemonTarget(hubID)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			removed, err := svc.Uninstall(ctx)
			if errors.Is(err, loginsvc.ErrUnsupported) {
				return usage("%v", err)
			}
			if o.json {
				if removed == nil {
					removed = []string{}
				}
				if werr := writeJSON(cmd.OutOrStdout(), map[string]any{"removed": removed}); werr != nil {
					return werr
				}
				return err
			}
			if len(removed) == 0 && err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "No login service installed.")
			}
			for _, p := range removed {
				fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", p)
			}
			if err == nil && len(removed) > 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "The daemon is stopped; `longarm daemon start` (or any forward) starts it on demand again.")
			}
			return err
		},
	}
	c.Flags().StringVar(&hubID, "hub", "", "hub id (default: the default hub)")
	return c
}

func daemonRestartCommand(o *options) *cobra.Command {
	var hubID string
	c := &cobra.Command{
		Use:   "restart",
		Short: "Restart the client daemon (through its login service when installed)",
		Long: `Restarts the client daemon so it picks up the certificate its config
directory holds now. Saved forward profiles come back only through the
login service's forward-up unit or ` + "`lazylongarm forward up`" + `.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, client, svc, err := o.daemonTarget(hubID)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			how := "longarm daemon stop + start"
			if svc.Installed() {
				how = "login service " + svc.DaemonName()
				err = svc.Restart(ctx)
			} else {
				if serr := client.DaemonStop(ctx); serr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "! longarm daemon stop: %s\n", firstLine(serr.Error()))
				}
				err = client.DaemonStart(ctx)
			}
			if err != nil {
				return err
			}
			stopWait := o.waiting(cmd, "Waiting for the client daemon")
			ds, err := flows.WaitDaemon(ctx, client, 30*time.Second)
			stopWait()
			if o.json {
				if werr := writeJSON(cmd.OutOrStdout(), map[string]any{"via": how, "daemon": ds}); werr != nil {
					return werr
				}
				return err
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "restarted (%s): pid %d\n", how, ds.PID)
			return nil
		},
	}
	c.Flags().StringVar(&hubID, "hub", "", "hub id (default: the default hub)")
	return c
}
