package tui

import (
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
)

// toolArgs pins dashboard handoffs to the client the user sees. A handoff
// starts a fresh command tree, otherwise inheriting the shell's hub choice.
func (m *Model) toolArgs(args []string) []string {
	if m.hub == nil || len(args) < 2 || slices.Contains(args, "--hub") {
		return args
	}
	switch args[0] {
	case "user", "job", "worker", "peer", "forward", "companion", "mount":
	case "hub":
		if args[1] != "panel-user" && args[1] != "panel-access" {
			return args
		}
	default:
		return args
	}
	return append([]string{"--hub", m.hub.ID}, args...)
}

func (m *Model) aliasHub() string {
	if m.hub != nil && len(m.cfg.Hubs) > 1 {
		return m.hub.ID
	}
	return ""
}

// Re-reading a config may change the persisted default, not this session.
func (m *Model) reloadClient(cfg *config.Config) error {
	id := ""
	if m.hub != nil {
		id = m.hub.ID
	}
	if err := hubshare.SelectClient(cfg, id); err != nil {
		return err
	}
	m.setConfig(cfg)
	return nil
}

func (m *Model) openHubs() {
	switch {
	case m.cfg == nil || m.hub == nil:
		return
	case m.panel != nil:
		m.setStatus("warn", "Close the panel tunnel first (3, then p)")
	case m.panelPending || m.toolBusy || m.fwdBusy || m.mutations != 0:
		m.setStatus("warn", "Wait for the current operation to finish before switching hubs")
	default:
		m.overlay = "hubs"
		for i, h := range m.cfg.Hubs {
			if h.ID == m.hub.ID {
				m.hubIndex = i
			}
		}
	}
}

func (m *Model) moveHub(delta int) {
	m.hubIndex = max(0, min(len(m.cfg.Hubs)-1, m.hubIndex+delta))
}

func (m *Model) hubKey(k string) tea.Cmd {
	switch k {
	case "q", "esc", "H":
		m.overlay = ""
	case "j", "down":
		m.moveHub(1)
	case "k", "up":
		m.moveHub(-1)
	case "enter":
		return m.chooseHub(m.hubIndex)
	case "a", "i":
		m.overlay = ""
		if k == "i" {
			return m.runTool("Import client profile", "profile", "import")
		}
		return m.runTool("Add client profile", "profile", "add")
	case "D":
		if m.cfg.Hubs[m.hubIndex].ID != m.hub.ID {
			m.setStatus("warn", "Switch with Enter before saving a new default")
			return nil
		}
		m.overlay = ""
		return m.runTool("Set default profile", "profile", "use", m.hub.ProfileName())
	}
	return nil
}

func (m *Model) hubChoice(i int) string {
	h := m.cfg.Hubs[i]
	line := "  " + h.ProfileName()
	if p := h.Profile; p != nil {
		line += "  " + p.User + " (" + p.Role + ")"
	}
	if h.ID == m.hub.ID {
		line += "  [current]"
	}
	if h.ID == m.cfg.DefaultID() {
		line += "  [default]"
	}
	return line + "  " + h.Address
}

func (m *Model) hubBox(l layout) []string {
	footer := "Enter switch · a add · i import · Esc cancel"
	if m.cfg.Hubs[m.hubIndex].ID == m.hub.ID && m.hub.ID != m.cfg.DefaultID() {
		footer = "D set default · a add · i import · Esc cancel"
	}
	return m.th.Box(l.modalLines, l.modal.W, l.modal.H, theme.BoxOpts{Title: "Client profiles · this dashboard only", Footer: footer, Focused: true})
}

func (m *Model) chooseHub(i int) tea.Cmd {
	m.overlay = ""
	id := m.cfg.Hubs[i].ID
	if id == m.hub.ID {
		return nil
	}
	// SelectClient normalizes the chosen directory in place. Do not mutate
	// the old snapshot if the selected profile fails validation.
	cfg := *m.cfg
	cfg.Hubs = slices.Clone(cfg.Hubs)
	if err := hubshare.SelectClient(&cfg, id); err != nil {
		m.setStatus("err", shortErr(err))
		return nil
	}
	m.setConfig(&cfg)
	m.clientGen++
	m.copyGen++
	m.logToken++
	m.hubGen++
	m.refreshing, m.fwdPending, m.hubPending = false, false, false
	m.rows, m.jobs, m.fwd, m.whoami = nil, nil, nil, nil
	m.hubChecks, m.doctor = nil, nil
	m.lastOK, m.refreshErr, m.fwdErr = time.Time{}, "", ""
	m.selected = [tabCount]string{}
	m.clearUsers()
	m.jumpReady, m.jumpPorts, m.jumpSince = false, false, time.Time{}
	m.press, m.drag, m.detailScroll = nil, nil, 0
	m.focusDetail, m.detailFollow = false, m.tab == tabJobs
	clear(m.execOut)
	clear(m.logs)
	clear(m.fwdHTTP)
	m.setStatus("ok", fmt.Sprintf("Profile %s · this dashboard only (H then D to save as default)", m.hub.ProfileName()))
	cmds := []tea.Cmd{m.refresh(), m.loadWhoAmI(), m.loadForwards()}
	if m.tab == tabHub {
		cmds = append(cmds, m.loadHub())
	}
	return tea.Batch(cmds...)
}
