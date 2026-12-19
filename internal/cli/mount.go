package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
	"github.com/daviddwlee84/lazylongarm/internal/mount"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

// Keep tests and previews independent of actual Finder sessions.
type mountOps struct {
	prepare func(*config.Config, string, string, string, bool) (mount.Spec, error)
	open    func(context.Context, mount.Spec) (mount.Session, error)
	list    func() ([]mount.Session, error)
	close   func(context.Context, string) error
	reveal  func(context.Context, string) error
	login   func(context.Context, string) (string, string, error)
}

type mountCLI struct {
	*options
	*mountOps
}

type mountFlags struct {
	worker, remote, backend, save, profile string
	rw, noOpen, interactive                bool
	applyOptions
}

func mountCommand(o *options) *cobra.Command {
	ops := o.deps.mounts
	if ops == nil {
		ops = &mountOps{prepare: mount.Prepare, open: mount.Open, list: mount.List, close: mount.Close, reveal: mount.Reveal, login: mount.Login}
	}
	m := mountCLI{o, ops}
	root := &cobra.Command{Use: "mount", Short: "Browse a worker directory in macOS Finder through Longarm SFTP", Args: cobra.ArbitraryArgs, RunE: groupHelp}
	root.AddCommand(m.openCommand(), m.closeCommand(),
		&cobra.Command{Use: "ls", Aliases: []string{"list"}, Short: "List local sessions across hubs, even when the hub is offline", Args: noArgs, RunE: m.ls},
		&cobra.Command{Use: "login <id>", Short: "Show a WebDAV session login temporarily on this terminal", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			if !m.interactive(cmd) {
				return usage("mount login requires an interactive terminal without --json")
			}
			s, err := m.lookup(args[0])
			if err != nil {
				return err
			}
			if s.Spec.Backend != "webdav" {
				return usage("only WebDAV uses a Finder login")
			}
			return m.showLogin(cmd, s)
		}},
		&cobra.Command{Use: "doctor", Short: "Check local Finder mount prerequisites without contacting a worker", Args: noArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			checks := mount.Doctor()
			sessions, err := m.list()
			if err != nil {
				checks["sessions"] = "cannot inspect local sessions: " + err.Error()
			} else {
				checks["sessions"] = fmt.Sprintf("%d local; see mount ls for details", len(sessions))
				for _, session := range sessions {
					state := session.State
					if session.Problem != "" {
						state += " — " + session.Problem
					}
					checks["session "+session.ID] = state
				}
			}
			if o.json {
				return writeJSON(cmd.OutOrStdout(), checks)
			}
			var lines []string
			for key, val := range checks {
				lines = append(lines, key+": "+val)
			}
			slices.Sort(lines)
			fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n"))
			return nil
		}})
	return root
}

func (m mountCLI) openCommand() *cobra.Command {
	var f mountFlags
	c := &cobra.Command{Use: "open [worker]", Short: "Mount a directory or reconnect a saved profile (read-only by default)", Args: cobra.MaximumNArgs(1),
		Example: `  lazylongarm mount open worker-1 --path /data --save datasets
  lazylongarm mount open --profile datasets
  lazylongarm mount open worker-1 --path /data --backend webdav --rw
  lazylongarm mount open worker-1 --path /data --backend webdav --no-open`,
		ValidArgsFunction: m.completeMachines(true), RunE: func(cmd *cobra.Command, args []string) error {
			if f.interactive && (!m.interactive(cmd) || f.dryRun || f.yes || f.profile != "") {
				return usage("--interactive needs a terminal and cannot be combined with --profile, --dry-run or --yes")
			}
			if f.profile != "" && (len(args) > 0 || cmd.Flags().Changed("path") || cmd.Flags().Changed("backend") || cmd.Flags().Changed("save")) {
				return usage("--profile replaces worker, --path, --backend and --save")
			}
			if len(args) == 1 {
				f.worker = args[0]
			} else if f.profile == "" {
				return usage("give a worker or --profile <name>")
			}
			h, err := m.requireHub("")
			if err != nil {
				return err
			}
			var bound string
			if f.profile != "" {
				p, ok := m.cfg.MountByName(f.profile)
				if !ok {
					return usage("no mount profile %q", f.profile)
				}
				if p.Hub != h.ID {
					return usage("mount profile %q belongs to hub %q; select it with --hub", p.Name, p.Hub)
				}
				f.worker, f.remote, f.backend, bound = p.Worker, p.Path, p.Backend, p.Identity
			}
			if f.interactive || (f.remote == "" && m.interactive(cmd) && !f.dryRun && !f.yes) {
				return m.form(cmd, h.ID, f)
			}
			if f.remote == "" {
				return usage("give --path <absolute-remote-directory> or --profile <name>")
			}
			err = m.start(cmd, f, bound)
			if errors.Is(err, errBack) {
				return wizard.ErrCanceled
			}
			return err
		}}
	flags := c.Flags()
	flags.StringVar(&f.remote, "path", "", "absolute directory on the worker (Ctrl+B to browse in the form)")
	flags.StringVar(&f.backend, "backend", "nfs", "nfs (local, unauthenticated, read-only) or webdav (Finder Connect to Server)")
	flags.BoolVar(&f.rw, "rw", false, "allow remote writes and deletes through WebDAV for this session only")
	flags.BoolVar(&f.noOpen, "no-open", false, "start the session without launching Finder")
	flags.BoolVar(&f.interactive, "interactive", false, "open the mount form and manage existing sessions for this worker")
	flags.StringVar(&f.save, "save", "", "save profile (lowercase letters, digits, - or _; never saves write access)")
	flags.StringVar(&f.profile, "profile", "", "open a named profile of the selected hub")
	bindMountReview(c, &f.applyOptions)
	_ = c.RegisterFlagCompletionFunc("profile", m.completeMountProfiles)
	_ = c.RegisterFlagCompletionFunc("backend", cobra.FixedCompletions([]string{"nfs", "webdav"}, cobra.ShellCompDirectiveNoFileComp))
	return c
}

func bindMountReview(c *cobra.Command, ao *applyOptions) {
	c.Flags().BoolVar(&ao.dryRun, "dry-run", false, "preview without changing anything")
	c.Flags().BoolVarP(&ao.yes, "yes", "y", false, "skip Review (required outside a terminal)")
}

func mountReview(s mount.Spec, title string) *plan.Plan {
	mode := "read-only"
	if s.RW {
		mode = "read & write"
	}
	return &plan.Plan{Kind: "mount", Title: title, Key: s.Hub + "/" + s.Worker, Summary: [][2]string{{"hub", s.Hub}, {"worker", s.Worker}, {"remote", s.Path}, {"backend", s.Backend}, {"access", mode}}}
}

func (m mountCLI) start(cmd *cobra.Command, f mountFlags, bound string) error {
	if _, msg := m.validate(f); msg != "" {
		return usage("%s", msg)
	}
	stopWait := m.waiting(cmd, "Checking the SSH route")
	s, err := m.prepare(m.cfg, f.worker, f.remote, f.backend, f.rw)
	stopWait()
	if err != nil {
		return err
	}
	if bound != "" && s.Identity != bound {
		return fmt.Errorf("mount profile %q belongs to a different client; verify your hub and worker", f.profile)
	}
	p := mountReview(s, "Mount in Finder")
	p.Summary = append(p.Summary, [2]string{"route", "Longarm SFTP (no SSH config required)"})
	if s.Backend == "nfs" {
		p.Warnings = append(p.Warnings, "Loopback NFS has no login. Other users on this Mac may read the directory.")
	}
	if s.RW {
		p.Warnings = append(p.Warnings, "Finder can write metadata and modify or delete remote files. Allow cached changes to finish uploading before disconnecting.")
	}
	if !f.noOpen {
		action := "open after startup"
		if s.Backend == "webdav" {
			action = "activate Finder; connect with ⌘K as finder (temporary password)"
		}
		p.Summary = append(p.Summary, [2]string{"Finder", action})
	}
	profile := config.Mount{Name: f.save, Hub: s.Hub, Worker: s.Worker, Path: s.Path, Backend: s.Backend, Identity: s.Identity}
	if f.save != "" {
		check := *m.cfg
		check.Mounts = slices.Clone(m.cfg.Mounts)
		if err := check.AddMount(profile); err != nil {
			return usage("%v", err)
		}
		p.Summary = append(p.Summary, [2]string{"save profile", f.save})
		if strings.Contains(f.save, "_") {
			p.Warnings = append(p.Warnings, "Older clients before v0.11.2 cannot load profile names containing underscores.")
		}
	}
	if f.dryRun {
		return m.printPlan(cmd, p)
	}
	if err := m.review(cmd, p, f.applyOptions); err != nil {
		return err
	}
	finishWait := m.waiting(cmd, "Starting the "+f.backend+" mount")
	session, err := m.open(cmd.Context(), s)
	finishWait()
	if err != nil {
		if session.ID != "" {
			return fmt.Errorf("session %s: %w; inspect mount ls before mount close %s", session.ID, err, session.ID)
		}
		return err
	}
	if f.save != "" {
		err = m.cfg.Update(func(c *config.Config) error {
			h, ok := c.Hub(s.Hub)
			before, _ := m.cfg.Hub(s.Hub)
			if !ok || before == nil || before.Address != h.Address || before.CAFingerprint != h.CAFingerprint || (len(c.Hubs) > 1) != (len(m.cfg.Hubs) > 1) {
				return config.ErrConflict
			}
			oldDir, err := hubshare.ClientDir(before.ConfigDir)
			if err != nil {
				return err
			}
			newDir, err := hubshare.ClientDir(h.ConfigDir)
			if err != nil {
				return err
			}
			if oldDir != newDir {
				return config.ErrConflict
			}
			return c.AddMount(profile)
		})
		if err != nil {
			return fmt.Errorf("session %s started but profile not saved: %w; see mount ls or mount close %s", session.ID, err, session.ID)
		}
	}
	return m.present(cmd, session, !f.noOpen)
}

func (m mountCLI) lookup(id string) (mount.Session, error) {
	rows, err := m.list()
	if err != nil {
		return mount.Session{}, err
	}
	for _, s := range rows {
		if s.ID == id {
			if m.hubID != "" && s.Spec.Hub != m.hubID {
				return mount.Session{}, usage("session %q belongs to %q; select it with --hub", id, s.Spec.Hub)
			}
			return s, nil
		}
	}
	return mount.Session{}, usage("unknown mount %q; see mount ls", id)
}

func (m mountCLI) closeCommand() *cobra.Command {
	var ao applyOptions
	c := &cobra.Command{Use: "close <id>", Short: "Unmount a session by its local ID without forcing pending writes", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		s, err := m.lookup(args[0])
		if err != nil {
			return err
		}
		err = m.stop(cmd, s, ao)
		if errors.Is(err, errBack) {
			return wizard.ErrCanceled
		}
		return err
	}}
	bindMountReview(c, &ao)
	return c
}

func (m mountCLI) stop(cmd *cobra.Command, s mount.Session, ao applyOptions) error {
	p := mountReview(s.Spec, "Close Finder mount")
	p.Summary = append(p.Summary, [2]string{"session", s.ID}, [2]string{"state", s.State})
	if ao.dryRun {
		return m.printPlan(cmd, p)
	}
	if err := m.review(cmd, p, ao); err != nil {
		return err
	}
	stop := m.waiting(cmd, "Closing the mount")
	err := m.close(cmd.Context(), s.ID)
	stop()
	if err != nil {
		return err
	}
	if m.json {
		return writeJSON(cmd.OutOrStdout(), map[string]string{"id": s.ID, "state": "closed"})
	}
	text := "Closed mount " + s.ID
	if m.dashboardStatus != nil {
		*m.dashboardStatus = text
	}
	fmt.Fprintln(cmd.OutOrStdout(), text)
	return nil
}

// Print only public session details, never the client directory or binding.
type mountRow struct {
	ID       string `json:"id"`
	Hub      string `json:"hub"`
	Worker   string `json:"worker"`
	Path     string `json:"path"`
	Backend  string `json:"backend"`
	RW       bool   `json:"rw"`
	State    string `json:"state"`
	Location string `json:"location"`
	Problem  string `json:"problem,omitempty"`
}

func publicMount(s mount.Session) mountRow {
	return mountRow{s.ID, s.Spec.Hub, s.Spec.Worker, s.Spec.Path, s.Spec.Backend, s.Spec.RW, s.State, s.Location, s.Problem}
}
func (r mountRow) String() string {
	mode := "ro"
	if r.RW {
		mode = "rw"
	}
	text := fmt.Sprintf("%s  %s/%s:%s  %s %s  %s  %s", r.ID, r.Hub, r.Worker, r.Path, r.Backend, mode, r.State, r.Location)
	if r.Problem != "" {
		text += " — " + r.Problem
	}
	return text
}
func (m mountCLI) ls(cmd *cobra.Command, _ []string) error {
	sessions, err := m.list()
	if err != nil {
		return err
	}
	rows := make([]mountRow, 0, len(sessions))
	for _, session := range sessions {
		if m.hubID == "" || session.Spec.Hub == m.hubID {
			rows = append(rows, publicMount(session))
		}
	}
	if m.json {
		return writeJSON(cmd.OutOrStdout(), map[string]any{"mounts": rows})
	}
	if len(rows) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No local Finder sessions.")
	}
	for _, r := range rows {
		fmt.Fprintln(cmd.OutOrStdout(), r)
	}
	return nil
}
