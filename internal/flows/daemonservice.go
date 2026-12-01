package flows

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/loginsvc"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
)

// DaemonService is the client daemon's login service (*loginsvc.Service):
// once installed, the service manager owns the daemon, so restarts go
// through it instead of `longarm daemon stop` / `start`.
type DaemonService interface {
	Installed() bool
	Restart(ctx context.Context) error
}

var _ DaemonService = loginsvc.Service{}

// restartClientDaemon brings the client daemon up with the certificate the
// config directory holds now (the daemon keeps the identity it started
// with). Failures are logged, not returned: only port forwards need it.
func restartClientDaemon(ctx context.Context, env *plan.Env, client LongarmClient, svc DaemonService) {
	if svc != nil && svc.Installed() {
		if err := svc.Restart(ctx); err != nil {
			env.Logf("  ! restart the client daemon's login service: %v", err)
		}
		return
	}
	if err := client.DaemonStart(ctx); err != nil {
		env.Logf("  ! longarm daemon start: %v", err)
	}
}

// serviceManaged reports whether a login service supervises the daemon.
func serviceManaged(svc DaemonService) bool { return svc != nil && svc.Installed() }

func daemonBefore(svc DaemonService) plan.Action {
	if serviceManaged(svc) {
		return plan.Action{Where: "local", Display: "keep the client daemon (its login service restarts it after the join)"}
	}
	return plan.Action{Where: "local", Display: "longarm daemon stop"}
}

func daemonAfter(svc DaemonService) plan.Action {
	if serviceManaged(svc) {
		return plan.Action{Where: "local", Display: "restart the client daemon through its login service"}
	}
	return plan.Action{Where: "local", Display: "longarm daemon start"}
}

// DaemonClient is what the daemon-service flow needs from longarm.
type DaemonClient interface {
	DaemonStatus(ctx context.Context) (longarm.DaemonState, error)
	DaemonStop(ctx context.Context) error
}

// DaemonServiceRequest describes `daemon install`.
type DaemonServiceRequest struct {
	Service loginsvc.Service
	Spec    loginsvc.Spec
	User    string // this machine's login name (systemd linger check)
	HubID   string // shown in the summary ("" = Longarm's default config)
}

// BuildDaemonInstall plans installing the client daemon as a login service:
// retire hand-written units, stop a daemon nobody supervises, write the
// units, load them and wait for the daemon.
func BuildDaemonInstall(ctx context.Context, req DaemonServiceRequest, client DaemonClient) (*plan.Plan, error) {
	svc := req.Service
	mgr, err := svc.Manager()
	if err != nil {
		return nil, err
	}
	units, err := svc.Units(req.Spec)
	if err != nil {
		return nil, err
	}
	cfg := req.Spec.ConfigDir
	if cfg == "" {
		cfg = "Longarm's default (~/.config/longarm)"
	}
	p := &plan.Plan{
		Kind:  "daemon-install",
		Key:   strings.TrimSuffix(svc.DaemonName(), ".service"),
		Title: "Keep this machine's Longarm client daemon running (login service)",
		Summary: [][2]string{
			{"service manager", string(mgr)},
			{"client config", cfg},
			{"daemon", req.Spec.Longarm + " daemon run"},
		},
	}
	if req.HubID != "" {
		p.Summary = append(p.Summary, [2]string{"hub", req.HubID})
	}
	if req.Spec.Forwards {
		p.Summary = append(p.Summary, [2]string{"at login", req.Spec.Lazylongarm + " forward up (saved [[forwards]] profiles)"})
	} else {
		p.Summary = append(p.Summary, [2]string{"at login", "daemon only (--no-forwards)"})
	}
	if mgr == loginsvc.Systemd && req.User != "" {
		if linger, ok := svc.Linger(ctx, req.User); ok && !linger {
			p.Warnings = append(p.Warnings, "systemd stops user services when "+req.User+" logs out and starts them only at login: for a headless machine run `sudo loginctl enable-linger "+req.User+"`")
		}
	}

	if foreign := svc.Foreign(); len(foreign) > 0 {
		var acts []plan.Action
		for _, f := range foreign {
			acts = append(acts, plan.Action{Where: "local", Display: "stop " + f + " and rename it to *.disabled-by-lazylongarm"})
		}
		p.Warnings = append(p.Warnings, "another login service already runs `longarm daemon run`; two supervisors would fight over the daemon, so it is retired (rename the file back to restore it)")
		p.Steps = append(p.Steps, plan.Step{
			ID: "retire-foreign", Title: "Retire other login services that run the daemon", Idempotent: true, Actions: acts,
			Check: func(ctx context.Context, env *plan.Env) (bool, error) { return len(svc.Foreign()) == 0, nil },
			Apply: func(ctx context.Context, env *plan.Env) error {
				for _, f := range svc.Foreign() {
					dst, err := svc.RetireForeign(ctx, f)
					if err != nil {
						return err
					}
					env.Logf("  retired %s → %s", f, dst)
				}
				return nil
			},
		})
	}

	p.Steps = append(p.Steps, plan.Step{
		ID: "stop-unmanaged", Title: "Stop a client daemon no service manager supervises", Idempotent: true,
		Actions: []plan.Action{{Where: "local", Display: "longarm daemon stop (only when it runs outside the login service)"}},
		Check: func(ctx context.Context, env *plan.Env) (bool, error) {
			if st := svc.Status(ctx); st.Loaded {
				return true, nil
			}
			ds, err := client.DaemonStatus(ctx)
			if err != nil {
				return false, nil
			}
			return !ds.Running, nil
		},
		Apply: func(ctx context.Context, env *plan.Env) error { return client.DaemonStop(ctx) },
	})

	var acts []plan.Action
	for _, u := range units {
		acts = append(acts, plan.Action{Where: "local", Display: "write " + u.Path})
	}
	p.Steps = append(p.Steps, plan.Step{
		ID: "write-units", Title: "Write the login service units", Idempotent: true, Actions: acts,
		Check: func(ctx context.Context, env *plan.Env) (bool, error) { return loginsvc.Same(units), nil },
		Apply: func(ctx context.Context, env *plan.Env) error {
			env.Set("units_changed", "yes")
			return loginsvc.Write(units)
		},
	})

	if fp, err := svc.ForwardsPath(); err == nil && !req.Spec.Forwards && fileExists(fp) {
		p.Steps = append(p.Steps, plan.Step{
			ID: "remove-forward-up", Title: "Remove the forward-up unit (--no-forwards)", Idempotent: true,
			Actions: []plan.Action{{Where: "local", Display: "stop and delete " + fp}},
			Check:   func(ctx context.Context, env *plan.Env) (bool, error) { return !fileExists(fp), nil },
			Apply: func(ctx context.Context, env *plan.Env) error {
				_, err := svc.RemoveForwards(ctx)
				return err
			},
		})
	}

	load := "launchctl bootstrap gui/$UID <unit> (bootout first)"
	if mgr == loginsvc.Systemd {
		load = "systemctl --user daemon-reload; enable + restart <unit>"
	}
	var names []string
	for _, u := range units {
		names = append(names, u.Name)
	}
	p.Steps = append(p.Steps, plan.Step{
		ID: "load", Title: "Load and start the login service", Idempotent: true,
		Actions: []plan.Action{{Where: "local", Display: load + "\nunits: " + strings.Join(names, ", ")}},
		Check: func(ctx context.Context, env *plan.Env) (bool, error) {
			st := svc.Status(ctx)
			return st.Loaded && st.Running && env.Get("units_changed") == "", nil
		},
		Apply: func(ctx context.Context, env *plan.Env) error { return svc.Load(ctx, units) },
		Verify: func(ctx context.Context, env *plan.Env) error {
			ds, err := WaitDaemon(ctx, client, 30*time.Second)
			if err != nil {
				return plan.WithFix(err, "look at "+daemonLog(req.Spec)+" and `"+statusHint(mgr, svc.DaemonName())+"`")
			}
			env.Logf("  daemon pid %d, hub connected: %v", ds.PID, ds.Hub.Connected)
			return nil
		},
	})
	return p, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func daemonLog(spec loginsvc.Spec) string {
	if spec.LogFile != "" {
		return spec.LogFile
	}
	if spec.ConfigDir != "" {
		return spec.ConfigDir + "/daemon.log"
	}
	return "~/.config/longarm/daemon.log"
}

func statusHint(m loginsvc.Manager, name string) string {
	if m == loginsvc.Launchd {
		return "launchctl print gui/$(id -u)/" + name
	}
	return "systemctl --user status " + name
}

// ErrDaemonWait: the daemon did not come up in time.
var ErrDaemonWait = errors.New("the longarm client daemon did not start")

// WaitDaemon polls `longarm daemon status` until a daemon runs.
func WaitDaemon(ctx context.Context, client DaemonClient, timeout time.Duration) (longarm.DaemonState, error) {
	deadline := time.Now().Add(timeout)
	var last error
	for {
		ds, err := client.DaemonStatus(ctx)
		if err == nil && ds.Running {
			return ds, nil
		}
		last = err
		if time.Now().After(deadline) {
			if last != nil {
				return ds, fmt.Errorf("%w within %s: %v", ErrDaemonWait, timeout, last)
			}
			return ds, fmt.Errorf("%w within %s", ErrDaemonWait, timeout)
		}
		select {
		case <-ctx.Done():
			return ds, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
