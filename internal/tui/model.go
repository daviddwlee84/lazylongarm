// Package tui is lazylongarm's dashboard: Fleet, Jobs, Hub, Ports and Users tabs over the
// same services as the CLI. Slow work runs in commands; results carry a
// generation so late answers never overwrite newer state. Wizards run as the
// same Cobra commands through Bubble Tea's terminal handoff.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/connection"
	"github.com/daviddwlee84/lazylongarm/internal/fleet"
	"github.com/daviddwlee84/lazylongarm/internal/forward"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/tailscalehost"
	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
)

// Options configure the dashboard.
type Options struct {
	Ctx        context.Context
	Config     *config.Config
	ReloadCfg  func() (*config.Config, error)
	RunCommand func(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) (status string, err error)
	Refresh    time.Duration
	Color      bool
	OpenURL    func(string) error
	// TailnetCheck reports whether this machine can open a tailnet URL
	// (default: tailscalehost.LocalCheck).
	TailnetCheck func(ctx context.Context, url string) (bool, string)
	// Mouse captures the mouse (click, wheel, drag-to-copy); M toggles it.
	Mouse bool
	// Clipboard writes the local clipboard; copies also go through the
	// terminal (OSC 52).
	Clipboard func(string) error
}

const (
	tabFleet = iota
	tabJobs
	tabHub
	tabPorts
	tabUsers
	tabCount
)

var tabNames = []string{"Fleet", "Jobs", "Hub", "Ports", "Users"}

// Model is the dashboard state.
type Model struct {
	opts   Options
	cfg    *config.Config
	client *longarm.Client
	hub    *config.Hub

	th            theme.Theme
	width, height int
	tab           int
	focusDetail   bool
	detailScroll  int
	detailFollow  bool   // keep the job log scrolled to its tail
	overlay       string // "", "help", "confirm", "yank", "hubs"
	hubIndex      int
	clientGen     uint64 // invalidates outstanding read-only messages across hub switches
	mutations     int    // background worker and job changes still in flight
	yankMenu      yankMenu
	copyGen       uint64
	confirm       *confirmation
	confirmFocus  int // 0 = the confirm button, 1 = Cancel (default)
	helpScroll    int
	pendingG      bool
	mouse         bool
	press         *press
	drag          *drag

	rows     []fleet.Row
	jobs     []longarm.FleetJob
	showDone bool
	// showRevoked lists revoked workers too. The hub keeps their records for
	// good (they drive its revocation list), so they are hidden by default,
	// like `longarm admin nodes` without --all.
	showRevoked               bool
	selected                  [tabCount]string // stable id per tab
	refreshGen                uint64
	refreshing                bool
	lastOK                    time.Time
	refreshErr                string
	whoami                    *longarm.WhoAmI
	users                     longarm.UserList
	usersPending, usersLoaded bool
	usersGen                  uint64
	usersErr                  string

	hubChecks  []fleet.HubCheck
	hubGen     uint64
	hubPending bool
	doctor     []longarm.DoctorCheck

	logs         map[string]logState
	logToken     uint64
	execOut      map[string]string
	status       string
	statusKind   string // ok, err, warn, pending, info
	toolBusy     bool
	panel        *connection.Tunnel
	panelPending bool
	panelNote    string // why the tunnel was used instead of the tailnet URL
	quitting     bool

	// jumpSince is set while `job run` has the terminal: the first refresh
	// after it returns selects a job created since then on the Jobs tab.
	jumpSince time.Time
	jumpReady bool
	// jumpPorts shows the Ports tab when the `forward start` form returns.
	jumpPorts bool

	fwd        []forward.Row
	fwdErr     string
	fwdGen     uint64
	fwdPending bool
	fwdBusy    bool
	fwdHTTP    map[string]forward.HTTPInfo // page title per running forward
}

type logState struct {
	text    string
	err     string
	fetched time.Time
	pending bool
}

type confirmation struct {
	title, body, button string
	run                 func() tea.Cmd
}

// New builds the model.
func New(opts Options) *Model {
	if opts.Refresh <= 0 {
		opts.Refresh = 5 * time.Second
	}
	if opts.Ctx == nil {
		opts.Ctx = context.Background()
	}
	if opts.TailnetCheck == nil {
		opts.TailnetCheck = tailscalehost.LocalCheck
	}
	m := &Model{opts: opts, th: theme.New(opts.Color, true), mouse: opts.Mouse, width: 100, height: 30, logs: map[string]logState{}, execOut: map[string]string{}, fwdHTTP: map[string]forward.HTTPInfo{}}
	m.setConfig(opts.Config)
	return m
}

func (m *Model) setConfig(cfg *config.Config) {
	m.cfg = cfg
	m.hub = nil
	if cfg != nil {
		if h, ok := cfg.Hub(""); ok {
			m.hub = h
		}
	}
	dir := ""
	if m.hub != nil {
		dir = m.hub.ConfigDir
	}
	m.client = &longarm.Client{ConfigDir: dir}
}

// Init starts the first refresh and the ticker.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.refresh(), tick(m.opts.Refresh), m.loadWhoAmI(), m.loadForwards(), tea.RequestBackgroundColor)
}

type tickMsg time.Time

func tick(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickMsg(t) })
}

type refreshMsg struct {
	gen      uint64
	nodes    []longarm.Node
	jobs     []longarm.FleetJob
	nodesErr error
	jobsErr  error
}

func (m *Model) refresh() tea.Cmd {
	if m.refreshing {
		return nil
	}
	m.refreshing = true
	m.refreshGen++
	gen, client, ctx := m.refreshGen, m.client, m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		type res struct {
			nodes []longarm.Node
			err   error
		}
		ch := make(chan res, 1)
		go func() {
			list, err := client.Workers(c)
			ch <- res{list.Nodes, err}
		}()
		jobs, jerr := client.Jobs(c, 200)
		r := <-ch
		return refreshMsg{gen: gen, nodes: r.nodes, jobs: jobs.Jobs, nodesErr: r.err, jobsErr: jerr}
	}
}

type whoamiMsg struct {
	gen uint64
	w   *longarm.WhoAmI
	err error
}

func (m *Model) loadWhoAmI() tea.Cmd {
	gen, client, ctx := m.clientGen, m.client, m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		w, err := client.WhoAmI(c)
		if err != nil {
			return whoamiMsg{gen: gen, err: err}
		}
		return whoamiMsg{gen: gen, w: &w}
	}
}

type hubStatusMsg struct {
	gen    uint64
	checks []fleet.HubCheck
	doctor []longarm.DoctorCheck
}

func (m *Model) loadHub() tea.Cmd {
	if m.hub == nil || m.hubPending {
		return nil
	}
	m.hubPending = true
	m.hubGen++
	gen, hub, client, ctx := m.hubGen, *m.hub, m.client, m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		checks := fleet.HubStatus(c, &hub)
		d, _ := client.Doctor(c)
		return hubStatusMsg{gen: gen, checks: checks, doctor: d.Checks}
	}
}

type logMsg struct {
	gen  uint64
	id   string
	text string
	err  error
}
type logDebounceMsg struct {
	token uint64
	id    string
}

func (m *Model) scheduleLog() tea.Cmd {
	j, ok := m.selectedJob()
	if !ok {
		return nil
	}
	m.logToken++
	token, id := m.logToken, j.Job.Spec.ID
	return tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg { return logDebounceMsg{token: token, id: id} })
}

func (m *Model) fetchLog(j longarm.FleetJob) tea.Cmd {
	id := j.Job.Spec.ID
	st := m.logs[id]
	st.pending = true
	m.logs[id] = st
	gen, client, ctx := m.clientGen, m.client, m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := client.Logs(c, j.Worker, id, 16384)
		return logMsg{gen: gen, id: id, text: string(out), err: err}
	}
}

type execMsg struct {
	gen    uint64
	worker string
	out    string
	err    error
}

func (m *Model) tryWorker(name string) tea.Cmd {
	m.execOut[name] = "running `uname -a`…"
	gen, client, ctx := m.clientGen, m.client, m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		out, err := client.Exec(c, name, "uname", "-a")
		return execMsg{gen: gen, worker: name, out: strings.TrimSpace(string(out)), err: err}
	}
}

type killMsg struct {
	id  string
	err error
}

func (m *Model) kill(j longarm.FleetJob) tea.Cmd {
	m.mutations++
	client, ctx := m.client, m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		err := client.Kill(c, j.Worker, j.Job.Spec.ID, j.Job.CreatedAt)
		return killMsg{id: j.Job.Spec.ID, err: err}
	}
}

// nodeOpMsg is the result of a worker operation run in the background
// (revoke, approve).
type nodeOpMsg struct {
	verb, name string
	err        error
}

func (m *Model) nodeOp(verb, name string, op func(context.Context, string) error) tea.Cmd {
	m.mutations++
	m.setStatus("pending", verb+" "+name+"…")
	ctx := m.opts.Ctx
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		return nodeOpMsg{verb: verb, name: name, err: op(c, name)}
	}
}

type panelMsg struct {
	t   *connection.Tunnel
	err error
}
type panelClosedMsg struct{ t *connection.Tunnel }

// panelRouteMsg is the result of checking whether this machine can open the
// hub's tailnet URL.
type panelRouteMsg struct {
	url string
	ok  bool
	why string
}

// togglePanel opens (or closes) the panel: the hub's tailnet/public URL when
// it has one (a tailnet URL only when this machine is on that tailnet), else
// a dashboard-owned tunnel to its loopback panel; the dashboard stays usable
// and closes the tunnel on exit.
func (m *Model) togglePanel() tea.Cmd {
	if m.panel != nil {
		_ = m.panel.Close()
		m.panel = nil
		m.setStatus("info", "panel tunnel closed")
		return nil
	}
	if m.hub == nil || m.panelPending {
		return nil
	}
	u := m.hub.PanelURL()
	if u == "" {
		return m.openTunnel("")
	}
	if m.hub.PanelMode() != config.PanelTailnet {
		m.openDirect(u, "")
		return nil
	}
	m.panelPending = true
	m.setStatus("pending", "checking Tailscale on this machine…")
	ctx, check := m.opts.Ctx, m.opts.TailnetCheck
	return func() tea.Msg {
		ok, why := check(ctx, u)
		return panelRouteMsg{url: u, ok: ok, why: why}
	}
}

// openDirect opens the hub's tailnet/public panel URL in the browser.
func (m *Model) openDirect(u, warn string) {
	if warn != "" {
		m.setStatus("warn", warn+"; opening "+u+" anyway (no SSH host for a tunnel)")
	} else {
		m.setStatus("ok", "panel: "+u+" ("+m.hub.PanelMode()+"; log in with a panel account + TOTP)")
	}
	if m.opts.OpenURL != nil {
		_ = m.opts.OpenURL(u)
	}
}

// openTunnel opens a dashboard-owned SSH tunnel to the hub's loopback panel;
// note says why it is used instead of the hub's URL ("" when that is not the
// question).
func (m *Model) openTunnel(note string) tea.Cmd {
	if m.hub == nil || m.hub.SSHHost == "" || m.panel != nil || m.panelPending {
		return nil
	}
	m.panelPending = true
	m.panelNote = note
	m.setStatus("pending", "opening the panel tunnel…")
	host, remote, ctx := m.hub.SSHHost, m.hub.Panel, m.opts.Ctx
	if remote == "" {
		remote = "127.0.0.1:7480"
	}
	return func() tea.Msg {
		t, err := connection.OpenTunnel(ctx, host, 0, remote)
		return panelMsg{t: t, err: err}
	}
}

func waitPanel(t *connection.Tunnel) tea.Cmd {
	return func() tea.Msg { <-t.Done(); return panelClosedMsg{t: t} }
}

// PanelURL is the local URL of the open panel tunnel ("" when closed).
func (m *Model) PanelURL() string {
	if m.panel == nil {
		return ""
	}
	return "http://" + m.panel.Address + "/"
}

// Close releases resources the dashboard owns (the panel tunnel).
func (m *Model) Close() {
	if m.panel != nil {
		_ = m.panel.Close()
		m.panel = nil
	}
}

type toolDoneMsg struct {
	status string // optional detail from the command, including partial results
	label  string
	err    error
}

// runTool hands the terminal to the same Cobra command used standalone.
func (m *Model) runTool(label string, args ...string) tea.Cmd {
	return m.startTool(label, false, args)
}

// runEditor is runTool for a command that hands over to $EDITOR: no "press
// a key" pause when it succeeds, the editor itself was the screen.
func (m *Model) runEditor(label string, args ...string) tea.Cmd {
	return m.startTool(label, true, args)
}

func (m *Model) startTool(label string, quiet bool, args []string) tea.Cmd {
	if m.toolBusy || m.opts.RunCommand == nil {
		return nil
	}
	m.toolBusy = true
	m.setStatus("pending", label+"…")
	task := &terminalTask{ctx: m.opts.Ctx, args: m.toolArgs(args), run: m.opts.RunCommand, quiet: quiet}
	return tea.Exec(task, func(err error) tea.Msg { return toolDoneMsg{label: label, status: task.status, err: err} })
}

// runJob opens the `job run` form (worker preselected; "" = auto) and, when
// it submitted a job, shows that job on return.
func (m *Model) runJob(worker string) tea.Cmd {
	args := []string{"job", "run", "--interactive"}
	if worker != "" {
		args = append(args, worker)
	}
	cmd := m.runTool("Run job", args...)
	if cmd != nil {
		m.jumpSince, m.jumpReady = time.Now().Add(-time.Minute), false // allow for clock skew with the hub
	}
	return cmd
}

// jumpToNewJob selects the newest job created since jumpSince, if any.
func (m *Model) jumpToNewJob() tea.Cmd {
	since := m.jumpSince
	m.jumpSince, m.jumpReady = time.Time{}, false
	var best *longarm.FleetJob
	for i, j := range m.jobs {
		t, err := time.Parse(time.RFC3339Nano, j.Job.CreatedAt)
		if err != nil || t.Before(since) {
			continue
		}
		if best == nil || j.Job.CreatedAt > best.Job.CreatedAt {
			best = &m.jobs[i]
		}
	}
	if best == nil {
		return nil
	}
	id := best.Job.Spec.ID + "@" + best.Job.CreatedAt
	cmd := m.switchTab(tabJobs)
	m.selected[tabJobs] = id
	if _, ok := m.selectedJob(); !ok { // finished long ago already: show old jobs
		m.showDone = true
		m.selected[tabJobs] = id
	}
	return tea.Batch(cmd, m.scheduleLog())
}

// runProcess hands the terminal to a longarm subcommand (ssh, logs -f).
func (m *Model) runProcess(label string, args ...string) tea.Cmd {
	if m.toolBusy {
		return nil
	}
	cmd, err := m.client.Command(m.opts.Ctx, args...)
	if err != nil {
		m.setStatus("err", err.Error())
		return nil
	}
	m.toolBusy = true
	m.setStatus("pending", label+"…")
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return toolDoneMsg{label: label, err: err} })
}

type terminalTask struct {
	ctx         context.Context
	args        []string
	run         func(context.Context, []string, io.Reader, io.Writer, io.Writer) (string, error)
	status      string
	in          io.Reader
	out, errOut io.Writer
	quiet       bool // no pause after a success
}

func (t *terminalTask) SetStdin(in io.Reader)   { t.in = in }
func (t *terminalTask) SetStdout(out io.Writer) { t.out = out }
func (t *terminalTask) SetStderr(out io.Writer) { t.errOut = out }
func (t *terminalTask) Run() error {
	status, err := t.run(t.ctx, t.args, t.in, t.out, t.errOut)
	t.status = status
	if errors.Is(err, wizard.ErrCanceled) || errors.Is(err, context.Canceled) {
		return err
	}
	if err == nil && t.quiet {
		return nil
	}
	label := "Finished"
	if err != nil {
		label = "Did not complete"
		fmt.Fprintln(t.errOut, "lazylongarm:", err)
	}
	_ = wizard.Pause(t.ctx, label, t.in, t.errOut)
	return err
}

var _ tea.ExecCommand = (*terminalTask)(nil)
var _ = exec.Command

// Update handles messages.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(20, msg.Width), max(8, msg.Height)
		return m, nil
	case tickMsg:
		cmds := []tea.Cmd{tick(m.opts.Refresh)}
		if !m.toolBusy {
			cmds = append(cmds, m.refresh(), m.loadForwards(), m.loadUsers())
			if j, ok := m.selectedJob(); ok && m.tab == tabJobs && j.Job.Active() {
				cmds = append(cmds, m.fetchLog(j))
			}
		}
		return m, tea.Batch(cmds...)
	case refreshMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.refreshing = false
		var errs []string
		if msg.nodesErr == nil {
			m.rows = fleet.Merge(m.cfg, msg.nodes)
		} else {
			errs = append(errs, "workers: "+shortErr(msg.nodesErr))
			if len(m.rows) == 0 {
				m.rows = fleet.Merge(m.cfg, nil)
			}
		}
		if msg.jobsErr == nil {
			m.jobs = msg.jobs
			sortJobs(m.jobs)
		} else {
			errs = append(errs, "jobs: "+shortErr(msg.jobsErr))
		}
		if len(errs) == 0 {
			m.lastOK, m.refreshErr = time.Now(), ""
		} else {
			m.refreshErr = strings.Join(errs, "; ")
		}
		m.clampSelection()
		if m.jumpReady && msg.jobsErr == nil {
			return m, m.jumpToNewJob()
		}
		if m.tab == tabJobs {
			if j, ok := m.selectedJob(); ok {
				if _, have := m.logs[j.Job.Spec.ID]; !have {
					return m, m.fetchLog(j)
				}
			}
		}
		return m, nil
	case whoamiMsg:
		if msg.gen != m.clientGen {
			return m, nil
		}
		m.whoami = msg.w
		if !m.isAdmin() {
			m.clearUsers()
		}
		return m, m.loadUsers()
	case usersMsg:
		if msg.gen != m.usersGen || !m.isAdmin() {
			return m, nil
		}
		m.usersPending = false
		m.usersLoaded = msg.err == nil
		m.usersErr = ""
		m.users = msg.list
		if msg.err != nil {
			m.users = longarm.UserList{}
			m.usersErr = shortErr(msg.err)
		}
		m.clampSelection()
		return m, nil
	case fwdListMsg:
		return m, m.onForwards(msg)
	case fwdOpMsg:
		return m, m.onFwdOp(msg)
	case fwdProbeMsg:
		if msg.gen != m.clientGen {
			return m, nil
		}
		m.fwdHTTP[msg.id] = msg.info
		return m, nil
	case hubStatusMsg:
		if msg.gen == m.hubGen {
			m.hubPending = false
			m.hubChecks, m.doctor = msg.checks, msg.doctor
		}
		return m, nil
	case logDebounceMsg:
		if msg.token != m.logToken {
			return m, nil
		}
		if j, ok := m.selectedJob(); ok && j.Job.Spec.ID == msg.id {
			return m, m.fetchLog(j)
		}
		return m, nil
	case logMsg:
		if msg.gen != m.clientGen {
			return m, nil
		}
		st := logState{text: msg.text, fetched: time.Now()}
		if msg.err != nil {
			st.err = shortErr(msg.err)
			st.text = m.logs[msg.id].text
		}
		m.logs[msg.id] = st
		return m, nil
	case execMsg:
		if msg.gen != m.clientGen {
			return m, nil
		}
		if msg.err != nil {
			m.execOut[msg.worker] = "✗ " + shortErr(msg.err)
		} else {
			m.execOut[msg.worker] = msg.out
		}
		return m, nil
	case killMsg:
		m.mutations--
		if msg.err != nil {
			m.setStatus("err", "kill "+short(msg.id)+": "+shortErr(msg.err)+" — refresh before retrying")
		} else {
			m.setStatus("ok", "killed "+short(msg.id))
		}
		return m, m.refresh()
	case nodeOpMsg:
		m.mutations--
		if msg.err != nil {
			m.setStatus("err", msg.verb+" "+msg.name+": "+shortErr(msg.err))
		} else {
			m.setStatus("ok", msg.verb+" "+msg.name+": done")
		}
		m.refreshing = false
		return m, m.refresh()
	case panelMsg:
		m.panelPending = false
		if msg.err != nil {
			m.setStatus("err", "panel tunnel: "+shortErr(msg.err))
			return m, nil
		}
		m.panel = msg.t
		if m.panelNote != "" {
			m.setStatus("warn", "panel: "+m.PanelURL()+" via SSH tunnel ("+m.panelNote+"); p closes, y copies")
		} else {
			m.setStatus("ok", "panel: "+m.PanelURL()+" (log in with a panel account + TOTP; p closes, y copies, U creates a login)")
		}
		if m.opts.OpenURL != nil {
			_ = m.opts.OpenURL(m.PanelURL())
		}
		return m, waitPanel(msg.t)
	case panelRouteMsg:
		m.panelPending = false
		if msg.ok || m.hub == nil || m.hub.SSHHost == "" {
			if m.hub != nil {
				m.openDirect(msg.url, msg.why)
			}
			return m, nil
		}
		return m, m.openTunnel(msg.why)
	case panelClosedMsg:
		if m.panel == msg.t {
			m.panel = nil
			m.setStatus("info", "panel tunnel ended")
		}
		return m, nil
	case toolDoneMsg:
		m.toolBusy = false
		if !m.jumpSince.IsZero() {
			m.jumpReady = msg.err == nil
			if msg.err != nil {
				m.jumpSince = time.Time{}
			}
		}
		switch {
		case msg.status != "" && msg.err != nil:
			m.setStatus("warn", msg.status)
		case msg.status != "":
			m.setStatus("ok", msg.status)
		case msg.err == nil:
			m.setStatus("ok", msg.label+": done")
		case errors.Is(msg.err, wizard.ErrCanceled), errors.Is(msg.err, context.Canceled):
			m.setStatus("info", msg.label+": canceled")
		default:
			m.setStatus("err", msg.label+": "+shortErr(msg.err))
		}
		if m.tab == tabUsers {
			m.usersGen++
			m.usersPending = false
		}
		if m.opts.ReloadCfg != nil {
			cfg, err := m.opts.ReloadCfg()
			if err == nil {
				err = m.reloadClient(cfg)
			}
			if err != nil {
				m.setStatus("err", "keeping previous client: "+shortErr(err))
			}
		}
		m.refreshing = false
		m.fwdPending = false
		m.fwdHTTP = map[string]forward.HTTPInfo{}
		cmds := []tea.Cmd{m.refresh(), m.loadWhoAmI(), m.loadForwards()}
		if m.jumpPorts {
			m.jumpPorts = false
			if msg.err == nil {
				cmds = append(cmds, m.switchTab(tabPorts))
			}
		}
		if m.tab == tabHub {
			m.hubPending = false
			cmds = append(cmds, m.loadHub())
		}
		return m, tea.Batch(cmds...)
	case tea.BackgroundColorMsg:
		m.th = theme.New(m.opts.Color, msg.IsDark())
		return m, nil
	case sshConfigMsg:
		if msg.gen != m.copyGen {
			return m, nil
		}
		if msg.err != nil {
			m.setStatus("err", "SSH config: "+shortErr(msg.err))
			return m, nil
		}
		return m, m.copyText("SSH config for "+msg.worker+" (no host key fetch)", msg.text)
	case copiedMsg:
		if msg.err != nil {
			m.setStatus("ok", "copied "+msg.what+" (through the terminal; local clipboard: "+shortErr(msg.err)+")")
		} else {
			m.setStatus("ok", "copied "+msg.what+" to the clipboard")
		}
		return m, nil
	case tea.MouseMsg:
		return m.mouseMsg(msg)
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *Model) setStatus(kind, msg string) { m.status, m.statusKind = msg, kind }

func (m *Model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		m.quitting = true
		return m, tea.Quit
	}
	m.press = nil
	if m.drag != nil && m.drag.done {
		m.drag = nil
	}
	switch m.overlay {
	case "hubs":
		return m, m.hubKey(k)
	case "yank":
		return m, m.yankKey(k)
	case "help":
		l := m.layout()
		switch k {
		case "esc", "?", "q", "enter":
			m.overlay = ""
		case "down", "j":
			m.scrollHelp(l, 1)
		case "up", "k":
			m.scrollHelp(l, -1)
		case "pgdown", "space":
			m.scrollHelp(l, max(1, l.modal.H-3))
		case "pgup":
			m.scrollHelp(l, -max(1, l.modal.H-3))
		}
		return m, nil
	case "confirm":
		switch k {
		case "y", "Y":
			return m, m.confirmChoose(0)
		case "n", "N", "esc", "q":
			return m, m.confirmChoose(1)
		case "left", "right", "h", "l", "tab", "shift+tab":
			m.confirmFocus = 1 - m.confirmFocus
		case "enter":
			return m, m.confirmChoose(m.confirmFocus)
		}
		return m, nil
	}
	if m.pendingG {
		m.pendingG = false
		if k == "g" {
			if m.focusDetail || m.tab == tabHub {
				m.scrollDetail(m.layout(), -1<<30)
				return m, nil
			}
			m.moveTo(0)
			return m, m.afterMove()
		}
	}
	switch k {
	case "q":
		m.quitting = true
		return m, tea.Quit
	case "?":
		m.overlay, m.helpScroll = "help", 0
		return m, nil
	case "H":
		if m.hub == nil && m.cfg != nil {
			return m, m.runTool("Import client profile", "profile", "import")
		}
		m.openHubs()
		return m, nil
	case "M":
		m.mouse = !m.mouse
		if m.mouse {
			m.setStatus("info", "mouse on: click tabs, rows and hints; wheel scrolls; drag over the right pane copies lines · M turns it off")
		} else {
			m.setStatus("info", "mouse off: the terminal's own text selection works again · M turns it back on")
		}
		return m, nil
	case "y":
		if m.tab == tabFleet {
			m.openYank()
			return m, nil
		}
		return m, m.yank()
	case "pgdown", "pgup":
		l := m.layout()
		page := max(1, l.detail.Inner().H-l.dPin-1)
		if k == "pgup" {
			page = -page
		}
		m.scrollDetail(l, page)
		return m, nil
	case "1", "2", "3", "4", "5":
		return m, m.switchTab(int(k[0] - '1'))
	case "left", "h", "shift+tab":
		if k == "shift+tab" && m.focusDetail {
			m.focusDetail = false
			return m, nil
		}
		return m, m.switchTab((m.tab + len(tabNames) - 1) % len(tabNames))
	case "right", "l":
		return m, m.switchTab((m.tab + 1) % len(tabNames))
	case "tab":
		m.focusDetail = !m.focusDetail
		return m, nil
	case "up", "k", "down", "j":
		delta := 1
		if k == "up" || k == "k" {
			delta = -1
		}
		if m.focusDetail || m.tab == tabHub {
			m.scrollDetail(m.layout(), delta)
			return m, nil
		}
		m.move(delta)
		return m, m.afterMove()
	case "g":
		m.pendingG = true
		return m, nil
	case "G", "end":
		if m.focusDetail || m.tab == tabHub {
			m.scrollDetail(m.layout(), 1<<30)
			return m, nil
		}
		m.moveTo(1 << 30)
		return m, m.afterMove()
	case "home":
		m.moveTo(0)
		return m, m.afterMove()
	case "r":
		m.refreshing = false
		cmds := []tea.Cmd{m.refresh(), m.loadWhoAmI()}
		if m.tab == tabHub {
			m.hubPending = false
			cmds = append(cmds, m.loadHub())
		}
		if j, ok := m.selectedJob(); ok && m.tab == tabJobs {
			cmds = append(cmds, m.fetchLog(j))
		}
		m.fwdPending = false
		m.fwdHTTP = map[string]forward.HTTPInfo{}
		cmds = append(cmds, m.loadForwards())
		m.setStatus("pending", "refreshing")
		return m, tea.Batch(cmds...)
	}
	for _, a := range m.actions() {
		if a.enabled && containsKey(a.keys, k) {
			return m, a.run()
		}
	}
	return m, nil
}

func (m *Model) switchTab(t int) tea.Cmd {
	m.tab = t
	m.focusDetail = false
	m.detailScroll, m.detailFollow, m.drag = 0, t == tabJobs, nil
	m.clampSelection()
	switch t {
	case tabUsers:
		return m.loadUsers()
	case tabHub:
		if m.hubChecks == nil {
			return m.loadHub()
		}
	case tabJobs:
		return m.scheduleLog()
	case tabPorts:
		return m.probeSelectedFwd()
	}
	return nil
}

func (m *Model) afterMove() tea.Cmd {
	m.detailScroll, m.detailFollow, m.drag = 0, m.tab == tabJobs, nil
	switch m.tab {
	case tabJobs:
		return m.scheduleLog()
	case tabPorts:
		return m.probeSelectedFwd()
	}
	return nil
}

// probeSelectedFwd reads the selected forward's page title once.
func (m *Model) probeSelectedFwd() tea.Cmd {
	if r, ok := m.selectedFwd(); ok {
		if _, have := m.fwdHTTP[r.ID()]; !have {
			return m.probeFwd(r)
		}
	}
	return nil
}

// ---- selection by identity ----

func (m *Model) ids() []string {
	switch m.tab {
	case tabFleet:
		rows := m.visibleRows()
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.Name
		}
		return out
	case tabJobs:
		var out []string
		for _, j := range m.visibleJobs() {
			out = append(out, j.Job.Spec.ID+"@"+j.Job.CreatedAt)
		}
		return out
	case tabUsers:
		var ids []string
		for _, u := range m.users.Users {
			ids = append(ids, u.Name)
		}
		return ids
	case tabPorts:
		out := make([]string, len(m.fwd))
		for i, r := range m.fwd {
			out[i] = r.ID()
		}
		return out
	}
	return nil
}

func (m *Model) index() int {
	ids := m.ids()
	for i, id := range ids {
		if id == m.selected[m.tab] {
			return i
		}
	}
	return 0
}

func (m *Model) move(delta int) { m.moveTo(m.index() + delta) }
func (m *Model) moveTo(i int) {
	ids := m.ids()
	if len(ids) == 0 {
		return
	}
	i = max(0, min(i, len(ids)-1))
	m.selected[m.tab] = ids[i]
}

func (m *Model) clampSelection() {
	for _, t := range []int{tabFleet, tabJobs, tabPorts, tabUsers} {
		saved := m.tab
		m.tab = t
		ids := m.ids()
		found := false
		for _, id := range ids {
			if id == m.selected[t] {
				found = true
			}
		}
		if !found && len(ids) > 0 {
			m.selected[t] = ids[0]
		}
		m.tab = saved
	}
}

func (m *Model) selectedRow() (fleet.Row, bool) {
	for _, r := range m.visibleRows() {
		if r.Name == m.selected[tabFleet] {
			return r, true
		}
	}
	return fleet.Row{}, false
}

// visibleRows are the Fleet rows shown: revoked workers only with t.
func (m *Model) visibleRows() []fleet.Row {
	if m.showRevoked {
		return m.rows
	}
	var out []fleet.Row
	for _, r := range m.rows {
		if r.State != "revoked" {
			out = append(out, r)
		}
	}
	return out
}

// revokedCount is how many Fleet rows are revoked workers.
func (m *Model) revokedCount() int {
	n := 0
	for _, r := range m.rows {
		if r.State == "revoked" {
			n++
		}
	}
	return n
}

func (m *Model) visibleJobs() []longarm.FleetJob {
	if m.showDone {
		return m.jobs
	}
	var out []longarm.FleetJob
	cutoff := time.Now().Add(-30 * time.Minute)
	for _, j := range m.jobs {
		if j.Job.Active() {
			out = append(out, j)
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, j.Job.EndedAt); err == nil && t.After(cutoff) {
			out = append(out, j)
		}
	}
	return out
}

func (m *Model) selectedJob() (longarm.FleetJob, bool) {
	for _, j := range m.visibleJobs() {
		if j.Job.Spec.ID+"@"+j.Job.CreatedAt == m.selected[tabJobs] {
			return j, true
		}
	}
	return longarm.FleetJob{}, false
}

func sortJobs(jobs []longarm.FleetJob) {
	sort.SliceStable(jobs, func(i, j int) bool {
		ai, aj := jobs[i].Job.Active(), jobs[j].Job.Active()
		if ai != aj {
			return ai
		}
		return jobs[i].Job.CreatedAt > jobs[j].Job.CreatedAt
	})
}

// ---- actions (one registry for keys, footer and help) ----

type action struct {
	id, label string
	keys      []string
	enabled   bool
	run       func() tea.Cmd
}

func (m *Model) actions() []action {
	var out []action
	hasHub := m.hub != nil
	switch m.tab {
	case tabUsers:
		return m.userActions()
	case tabFleet:
		row, ok := m.selectedRow()
		live := ok && row.InHub && row.State != "revoked"
		colabRow := live && row.Labels["provider"] == "colab"
		admin := m.whoami != nil && m.whoami.Role == "admin"
		mine := live && row.State != "pending" && row.Owner != "" && m.whoami != nil && row.Owner == m.whoami.User && (admin || m.whoami.CanShare) && !m.toolBusy
		revoked := m.revokedCount()
		out = append(out,
			action{"run", "run job", []string{"n"}, live && row.Online && !m.toolBusy, func() tea.Cmd { return m.runJob(row.Name) }},
			action{"add", "add worker", []string{"a"}, hasHub && !m.toolBusy, func() tea.Cmd { return m.runTool("Add worker", "worker", "add") }},
			action{"colab", "add Colab worker", []string{"C"}, hasHub && !m.toolBusy, func() tea.Cmd {
				return m.runTool("Add Colab worker", "worker", "colab", "add", "--interactive")
			}},
			action{"peer", "add peer (worker + client)", []string{"P"}, hasHub && !m.toolBusy, func() tea.Cmd { return m.runTool("Add peer", "peer", "add") }},
			action{"forward", "forward a port", []string{"f"}, live && row.Online && !m.toolBusy, func() tea.Cmd {
				cmd := m.runTool("Forward from "+row.Name, "forward", "start", "--interactive", row.Name)
				m.jumpPorts = cmd != nil
				return cmd
			}},
			// A disconnected worker may still have a local mount to close.
			action{"mount", "Finder mounts", []string{"m"}, hasHub && live && !m.toolBusy && companion.ValidWorkerName(row.Name) == nil, func() tea.Cmd {
				return m.runTool("Finder mounts for "+row.Name, "mount", "open", row.Name, "--interactive")
			}},
			action{"try", "try uname", []string{"x", "enter"}, ok && row.Online, func() tea.Cmd { return m.tryWorker(row.Name) }},
			action{"ssh", "longarm ssh", []string{"s"}, ok && row.InHub && !m.toolBusy, func() tea.Cmd { return m.runProcess("longarm ssh "+row.Name, "ssh", row.Name) }},
			action{"ssh-config", "set up SSH alias", []string{"S"}, live && !m.toolBusy && companion.ValidWorkerName(row.Name) == nil, func() tea.Cmd {
				return m.runTool("SSH alias for "+row.Name, "companion", "ssh-config", row.Name)
			}},
			action{"orca", "Orca server", []string{"O"}, live && !m.toolBusy && companion.ValidWorkerName(row.Name) == nil, func() tea.Cmd { return m.runTool("Orca on "+row.Name, "companion", "orca", "manage", row.Name) }},
			action{"remotes", "hc/herdr remote", []string{"R"}, ok && row.SSHHost != "" && !m.toolBusy, func() tea.Cmd {
				return m.runTool("Register "+row.Name+" in hc/herdr", "companion", "remotes", row.Name)
			}},
			action{"dotfiles", "dotfiles", []string{"D"}, ok && row.SSHHost != "" && !m.toolBusy, func() tea.Cmd {
				return m.runTool("Dotfiles on "+row.Name, "companion", "dotfiles", row.Name)
			}},
			action{"share", "share", []string{"w"}, mine, func() tea.Cmd { return m.runTool("Share worker", "worker", "share", row.Name) }},
			action{"unshare", "unshare", []string{"W"}, mine, func() tea.Cmd { return m.runTool("Unshare worker", "worker", "unshare", row.Name) }},
			action{"approve", "approve", []string{"A"}, ok && row.InHub && row.State == "pending" && admin, func() tea.Cmd {
				m.overlay, m.confirmFocus = "confirm", 1
				m.confirm = &confirmation{
					title:  "Approve " + row.Name,
					body:   fmt.Sprintf("Approve the pending node %s?\n\nIt joins the fleet and receives its certificate; every user may run jobs on it unless it has an owner.", row.Name),
					button: "Approve",
					run:    func() tea.Cmd { return m.nodeOp("approve", row.Name, m.client.AdminApprove) },
				}
				return nil
			}},
			action{"remove", map[bool]string{true: "remove Colab worker", false: "revoke"}[colabRow], []string{"X"}, live && !m.toolBusy, func() tea.Cmd {
				if colabRow { // its own reviewed flow also stops the Colab VM
					return m.runTool("Remove Colab worker "+row.Name, "worker", "colab", "rm", row.Name)
				}
				m.overlay, m.confirmFocus = "confirm", 1
				body := fmt.Sprintf("Revoke worker %s?\n\nThe hub revokes all its certificates; this cannot be undone. Its longarmd keeps running but can no longer connect. The hub keeps a revoked record (hidden here until t).", row.Name)
				if row.SSHHost != "" {
					body += "\n\nTo bring it back later: lazylongarm worker add --reenroll " + row.SSHHost
				}
				m.confirm = &confirmation{
					title:  "Revoke " + row.Name,
					body:   body,
					button: "Revoke",
					run:    func() tea.Cmd { return m.nodeOp("revoke", row.Name, m.client.WorkerRemove) },
				}
				return nil
			}},
			action{"revoked", map[bool]string{true: "hide revoked", false: fmt.Sprintf("show revoked (%d)", revoked)}[m.showRevoked], []string{"t"}, revoked > 0 || m.showRevoked, func() tea.Cmd {
				m.showRevoked = !m.showRevoked
				m.clampSelection()
				return nil
			}},
		)
	case tabJobs:
		j, ok := m.selectedJob()
		out = append(out,
			action{"run", "run job", []string{"n"}, hasHub && !m.toolBusy, func() tea.Cmd { return m.runJob("") }},
			action{"follow", "follow log", []string{"f"}, ok && !m.toolBusy, func() tea.Cmd {
				return m.runProcess("longarm logs -f", "logs", j.Worker, j.Job.Spec.ID, "-f", "--from", "-65536")
			}},
			action{"kill", "kill", []string{"K"}, ok && j.Job.Active(), func() tea.Cmd {
				m.overlay, m.confirmFocus = "confirm", 1
				m.confirm = &confirmation{
					title:  "Kill job " + short(j.Job.Spec.ID),
					body:   fmt.Sprintf("Kill %s on %s?\n\nThe job's process tree is terminated and the job ends as killed (exit 137). Only this generation (created %s) is affected.", jobLabel(j.Job), j.Worker, createdAt(j.Job.CreatedAt)),
					button: "Kill",
					run:    func() tea.Cmd { m.setStatus("pending", "killing "+short(j.Job.Spec.ID)); return m.kill(j) },
				}
				return nil
			}},
			action{"done", map[bool]string{true: "hide finished", false: "show finished"}[m.showDone], []string{"t"}, true, func() tea.Cmd {
				m.showDone = !m.showDone
				m.clampSelection()
				return m.scheduleLog()
			}},
		)
	case tabPorts:
		out = append(out, m.portsActions()...)
	case tabHub:
		out = append(out,
			action{"setup", map[bool]string{true: "rerun hub setup", false: "hub setup"}[hasHub], []string{"S"}, !m.toolBusy, func() tea.Cmd { return m.runTool("Hub setup", "hub", "setup") }},
			action{"import", "import hub", []string{"I"}, !hasHub && !m.toolBusy, func() tea.Cmd { return m.runTool("Hub import", "hub", "import") }},
			action{"panel", map[bool]string{true: "close panel", false: "web panel"}[m.panel != nil], []string{"p"}, hasHub && (m.hub.SSHHost != "" || m.hub.PanelURL() != "") && !m.panelPending, func() tea.Cmd { return m.togglePanel() }},
			action{"panel-user", "panel logins", []string{"U"}, hasHub && m.hub.SSHHost != "" && !m.toolBusy, func() tea.Cmd { return m.runTool("Panel login", "hub", "panel-user") }},
			action{"panel-access", "panel access", []string{"A"}, hasHub && m.hub.SSHHost != "" && !m.toolBusy, func() tea.Cmd { return m.runTool("Panel access", "hub", "panel-access") }},
		)
	}
	return out
}

// confirmChoose answers the open confirmation: 0 runs it, 1 cancels.
func (m *Model) confirmChoose(i int) tea.Cmd {
	c := m.confirm
	m.overlay, m.confirm = "", nil
	if i == 0 && c != nil {
		return c.run()
	}
	m.setStatus("info", "canceled")
	return nil
}

func createdAt(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Local().Format("Jan 2 15:04:05")
	}
	return s
}

func jobLabel(j longarm.Job) string {
	cmd := clip(oneLine(strings.Join(j.Spec.Argv, " ")), 120)
	if j.Spec.Name == "" {
		return "`" + cmd + "`"
	}
	return fmt.Sprintf("%q (%s)", oneLine(j.Spec.Name), cmd)
}

func containsKey(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

func short(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}
