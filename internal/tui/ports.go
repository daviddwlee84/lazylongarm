package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/forward"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

// The Ports tab: saved forward profiles ([[forwards]]) merged with the
// forwards the longarm daemon runs. Starting and stopping run in the
// background (they are quick and need no terminal); adding and saving hand
// the terminal to the `forward start` form.

type fwdListMsg struct {
	gen  uint64
	rows []forward.Row
	err  error
}

type fwdOpMsg struct {
	label string
	ok    string // status line on success
	err   error
	fix   string
	cfg   *config.Config // a config written by the operation
	probe string         // row id to probe afterwards
}

type fwdProbeMsg struct {
	gen  uint64
	id   string
	info forward.HTTPInfo
}

// loadForwards lists running forwards (a local `longarm forward --list`) and
// merges them with the profiles; it is cheap enough for every tick.
func (m *Model) loadForwards() tea.Cmd {
	if m.fwdPending {
		return nil
	}
	m.fwdPending = true
	m.fwdGen++
	gen, client, ctx := m.fwdGen, m.client, m.opts.Ctx
	var profiles []config.Forward
	if m.cfg != nil {
		profiles = m.cfg.ScopedForwards()
	}
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		running, err := client.Forwards(c)
		rows := forward.Merge(profiles, running, func(p int) bool { return forward.PortBusy("", p) })
		return fwdListMsg{gen: gen, rows: rows, err: err}
	}
}

func (m *Model) onForwards(msg fwdListMsg) tea.Cmd {
	if msg.gen != m.fwdGen {
		return nil
	}
	m.fwdPending = false
	m.fwdErr = ""
	if msg.err != nil {
		m.fwdErr = shortErr(msg.err)
	}
	m.fwd = msg.rows
	m.clampSelection()
	if m.tab == tabPorts {
		if r, ok := m.selectedFwd(); ok && r.Running() {
			if _, have := m.fwdHTTP[r.ID()]; !have {
				return m.probeFwd(r)
			}
		}
	}
	return nil
}

func (m *Model) selectedFwd() (forward.Row, bool) {
	for _, r := range m.fwd {
		if r.ID() == m.selected[tabPorts] {
			return r, true
		}
	}
	return forward.Row{}, false
}

func (m *Model) fwdRunning() int {
	n := 0
	for _, r := range m.fwd {
		if r.Running() {
			n++
		}
	}
	return n
}

// probeFwd reads the forwarded page's title (HTTP only; informational).
func (m *Model) probeFwd(r forward.Row) tea.Cmd {
	if !r.Running() {
		return nil
	}
	gen, ctx, id, u := m.clientGen, m.opts.Ctx, r.ID(), r.URL
	m.fwdHTTP[id] = forward.HTTPInfo{Err: "checking…"}
	return func() tea.Msg { return fwdProbeMsg{gen: gen, id: id, info: forward.Probe(ctx, u)} }
}

// fwdClient is the Longarm client of a profile's hub.
func (m *Model) fwdClient(hubID string) *longarm.Client {
	if hubID != "" && m.cfg != nil {
		if h, ok := m.cfg.Hub(hubID); ok {
			return &longarm.Client{ConfigDir: h.ConfigDir}
		}
	}
	return m.client
}

// startFwds checks and starts saved profiles in the background.
func (m *Model) startFwds(label string, profiles []config.Forward) tea.Cmd {
	if m.fwdBusy || len(profiles) == 0 {
		return nil
	}
	m.fwdBusy = true
	m.setStatus("pending", label+"…")
	ctx := m.opts.Ctx
	clients := make([]*longarm.Client, len(profiles))
	for i, p := range profiles {
		clients[i] = m.fwdClient(p.Hub)
	}
	return func() tea.Msg {
		started, already := 0, 0
		var fails []string
		fix := ""
		for i, p := range profiles {
			req := forward.Request{Name: p.Name, Worker: p.Worker, Remote: p.Remote, Local: p.LocalPort()}
			c, cancel := context.WithTimeout(ctx, 60*time.Second)
			plan := forward.Preflight(c, forward.ClientDeps(clients[i]), req)
			cancel()
			switch {
			case plan.Blocked:
				for _, ch := range plan.Checks {
					if ch.Status == "fail" {
						fails = append(fails, p.Name+": "+ch.Detail)
						if fix == "" {
							fix = ch.Fix
						}
						break
					}
				}
			case plan.AlreadyUp:
				already++
			default:
				c, cancel := context.WithTimeout(ctx, 60*time.Second)
				_, err := clients[i].ForwardStart(c, req.Worker, req.Remote, req.LocalPort(), "")
				cancel()
				if err != nil {
					fails = append(fails, p.Name+": "+shortErr(err))
				} else {
					started++
				}
			}
		}
		msg := fwdOpMsg{label: label}
		if len(profiles) == 1 {
			msg.probe = profiles[0].Name
		}
		if len(fails) > 0 {
			msg.err = fmt.Errorf("%s", strings.Join(fails, "; "))
			msg.fix = fix
			return msg
		}
		parts := []string{}
		if started > 0 {
			parts = append(parts, plural(started, "started"))
		}
		if already > 0 {
			parts = append(parts, fmt.Sprintf("%d already up", already))
		}
		msg.ok = label + ": " + strings.Join(parts, ", ")
		if len(profiles) == 1 && started == 1 {
			p := profiles[0]
			msg.ok = fmt.Sprintf("%s up: %s -> %s:%s (o opens, y copies the URL)", p.Name, p.URL(), p.Worker, p.Remote)
		}
		return msg
	}
}

func (m *Model) stopFwd(r forward.Row) tea.Cmd {
	if m.fwdBusy {
		return nil
	}
	m.fwdBusy = true
	m.setStatus("pending", "stopping "+r.Label())
	ctx, client := m.opts.Ctx, m.client
	if r.Saved {
		if p, ok := m.cfg.ForwardByName(r.Name); ok {
			client = m.fwdClient(p.Hub)
		}
	}
	return func() tea.Msg {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		err := client.ForwardStop(c, strconv.Itoa(r.Local))
		ok := fmt.Sprintf("stopped %s (127.0.0.1:%d)", r.Label(), r.Local)
		if r.Saved {
			ok += "; u starts it again"
		}
		return fwdOpMsg{label: "stop " + r.Label(), ok: ok, err: err}
	}
}

// removeFwd forgets a profile (stopping it first when it runs as saved).
func (m *Model) removeFwd(r forward.Row) tea.Cmd {
	if m.fwdBusy || m.opts.ReloadCfg == nil {
		return nil
	}
	m.fwdBusy = true
	m.setStatus("pending", "removing "+r.Name)
	ctx, client, reload := m.opts.Ctx, m.client, m.opts.ReloadCfg
	active := m.cfg.ActiveHub
	if p, ok := m.cfg.ForwardByName(r.Name); ok {
		client = m.fwdClient(p.Hub)
	}
	return func() tea.Msg {
		msg := fwdOpMsg{label: "remove " + r.Name, ok: "removed profile " + r.Name}
		if r.State == forward.StateUp {
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := client.ForwardStop(c, strconv.Itoa(r.Local))
			cancel()
			if err != nil {
				msg.err = err
				return msg
			}
			msg.ok += " and stopped it"
		}
		cfg, err := reload()
		if err == nil {
			cfg.ActiveHub = active
			err = cfg.Update(func(c *config.Config) error {
				p, ok := c.ForwardByName(r.Name)
				if !ok || !c.InScope(p.Hub) {
					return fmt.Errorf("profile %s no longer belongs to this hub", r.Name)
				}
				c.RemoveForward(r.Name)
				return nil
			})
		}
		msg.err, msg.cfg = err, cfg
		return msg
	}
}

func (m *Model) onFwdOp(msg fwdOpMsg) tea.Cmd {
	m.fwdBusy = false
	if msg.cfg != nil && msg.err == nil {
		msg.err = m.reloadClient(msg.cfg)
	}
	switch {
	case msg.err != nil && msg.fix != "":
		m.setStatus("err", msg.label+": "+shortErr(msg.err)+" — "+msg.fix)
	case msg.err != nil:
		m.setStatus("err", msg.label+": "+shortErr(msg.err))
	default:
		m.setStatus("ok", msg.ok)
	}
	if msg.probe != "" {
		delete(m.fwdHTTP, msg.probe)
	}
	m.fwdPending = false
	return m.loadForwards()
}

func (m *Model) portsActions() []action {
	r, ok := m.selectedFwd()
	running := ok && r.Running()
	var downSaved []config.Forward
	if m.cfg != nil {
		for _, row := range m.fwd {
			if row.Saved && row.State == forward.StateDown {
				if p, found := m.cfg.ForwardByName(row.Name); found {
					downSaved = append(downSaved, *p)
				}
			}
		}
	}
	return []action{
		{"open", "open in browser", []string{"o", "enter"}, running && m.opts.OpenURL != nil, func() tea.Cmd {
			if err := m.opts.OpenURL(r.URL); err != nil {
				m.setStatus("err", "open "+r.URL+": "+shortErr(err))
			} else {
				m.setStatus("ok", "opened "+r.URL)
			}
			return nil
		}},
		{"up", "start", []string{"u"}, ok && r.Saved && r.State == forward.StateDown && !m.fwdBusy, func() tea.Cmd {
			p, _ := m.cfg.ForwardByName(r.Name)
			return m.startFwds("start "+r.Name, []config.Forward{*p})
		}},
		{"down", "stop", []string{"d"}, running && !m.fwdBusy, func() tea.Cmd { return m.stopFwd(r) }},
		{"save", "save as profile", []string{"S"}, ok && r.State == forward.StateAdHoc && !m.toolBusy, func() tea.Cmd {
			return m.runTool("Save forward", saveFwdArgs(r)...)
		}},
		{"edit", "edit / rename", []string{"e"}, ok && r.Saved && !m.toolBusy, func() tea.Cmd {
			return m.runTool("Edit "+r.Name, "forward", "edit", "--interactive", r.Name)
		}},
		{"config", "edit config file", []string{"E"}, !m.toolBusy, func() tea.Cmd {
			return m.runEditor("Edit config", "settings", "edit")
		}},
		{"add", "new forward", []string{"a"}, !m.toolBusy, func() tea.Cmd {
			return m.runTool("New forward", "forward", "start", "--interactive")
		}},
		{"up-all", fmt.Sprintf("start all saved (%d)", len(downSaved)), []string{"U"}, len(downSaved) > 0 && !m.fwdBusy, func() tea.Cmd {
			return m.startFwds("start all saved", downSaved)
		}},
		{"remove", "delete profile", []string{"X"}, ok && r.Saved && !m.fwdBusy, func() tea.Cmd {
			m.overlay, m.confirmFocus = "confirm", 1
			body := fmt.Sprintf("Delete the saved forward %s (%s:%s -> 127.0.0.1:%d) from the config?", r.Name, r.Worker, r.Remote, r.Local)
			if r.State == forward.StateUp {
				body += "\n\nIt is running and is stopped first."
			}
			m.confirm = &confirmation{title: "Delete " + r.Name, body: body, button: "Delete", run: func() tea.Cmd { return m.removeFwd(r) }}
			return nil
		}},
	}
}

func (m *Model) portsList(l layout) (string, []string) {
	t := m.th
	key := func(k string) string { return t.Key.Render(k) }
	title := "Forwards"
	if m.fwdErr != "" {
		title = "Forwards · longarm forward --list failed"
	}
	if len(m.fwd) == 0 {
		lines := []string{"", t.Bold.Render("No forwards.")}
		if m.fwdErr != "" {
			lines = append(lines, t.Err.Render(m.fwdErr))
		}
		return title, append(lines,
			t.Muted.Render("Press ")+key("a")+t.Muted.Render(" to forward a worker port here, or ")+key("f")+t.Muted.Render(" on a worker in Fleet."),
			t.Muted.Render("Name it to keep it: saved forwards ([[forwards]] in the config) restart with ")+key("U")+t.Muted.Render("."),
		)
	}
	in := l.list.Inner()
	nw := max(8, min(in.W-28, 24))
	lines := []string{t.Muted.Render("  " + pad("NAME", nw) + " " + pad("STATE", 9) + " LOCAL")}
	sel := m.selected[tabPorts]
	for i := l.listOff; i < min(len(m.fwd), l.listOff+l.listRows); i++ {
		r := m.fwd[i]
		p := m.painter(r.ID() == sel)
		st := t.Muted
		switch r.State {
		case forward.StateUp:
			st = t.OK
		case forward.StateAdHoc:
			st = t.Info
		case forward.StateConflict:
			st = t.Err
		}
		name := r.Label()
		nameStyle := t.Text
		if !r.Saved {
			nameStyle = t.Muted
		}
		row := p.gutter() + p.r(t.Text, " ") + p.r(nameStyle, pad(clip(name, nw), nw)) + p.r(t.Text, " ") + p.r(st, pad(r.State, 9)) + p.r(t.Text, " ") + p.r(t.Text, ":"+strconv.Itoa(r.Local))
		lines = append(lines, p.fill(row, in.W))
	}
	return title, lines
}

func (m *Model) portsDetail() []string {
	t := m.th
	r, ok := m.selectedFwd()
	if !ok {
		return nil
	}
	lines := []string{t.Bold.Render(r.Label()), ""}
	state := t.Status(map[string]string{forward.StateUp: "ok", forward.StateAdHoc: "info", forward.StateConflict: "fail"}[r.State]).Render(r.State)
	lines = append(lines,
		m.kv("State", state),
		m.kv("URL", r.URL),
		m.kv("Worker", r.Worker),
		m.kv("Remote", r.Remote+t.Muted.Render("  (on the worker; a bare port is its 127.0.0.1)")),
		m.kv("Since", dash(r.Since)),
	)
	if r.Saved {
		lines = append(lines, m.kv("Saved", "profile "+r.Name+t.Muted.Render(" in "+m.cfgPath())))
	} else {
		lines = append(lines, m.kv("Saved", t.Muted.Render("no (ad-hoc; S saves it as a profile)")))
	}
	if r.Note != "" {
		lines = append(lines, "", t.Err.Render("! "+r.Note))
	}
	if r.Running() {
		info, have := m.fwdHTTP[r.ID()]
		v := t.Muted.Render("…")
		switch {
		case have && info.Err == "checking…":
			v = t.Pending.Render("checking…")
		case have && info.Err != "":
			v = t.Warn.Render(info.String()) + t.Muted.Render(" (fine for non-HTTP services)")
		case have:
			v = t.OK.Render(info.String())
		}
		lines = append(lines, "", m.kv("HTTP", v))
	}
	cmd := strings.Join(longarm.ForwardArgs(r.Worker, r.Remote, r.Local, ""), " ")
	lines = append(lines, "", t.Muted.Render("Equivalent commands:"),
		"  longarm "+cmd,
		fmt.Sprintf("  lazylongarm forward down %d", r.Local))
	if r.Saved {
		lines = append(lines, "  lazylongarm forward up "+r.Name, "  lazylongarm forward edit "+r.Name+" --name NEW")
	} else {
		lines = append(lines, fmt.Sprintf("  lazylongarm forward start %s %s %d --save NAME", r.Worker, r.Remote, r.Local))
	}
	return lines
}

func (m *Model) cfgPath() string {
	if m.cfg == nil || m.cfg.Path() == "" {
		return "the config"
	}
	return m.cfg.Path()
}

// saveFwdArgs opens the `forward start` form on a running ad-hoc forward, so
// naming it (Save as) records it as a profile and leaves it running.
func saveFwdArgs(r forward.Row) []string {
	return []string{"forward", "start", "--interactive", r.Worker, r.Remote, strconv.Itoa(r.Local)}
}
