package tui

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/fleet"
	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
)

type yankItem struct {
	key, label, text string
}

// Freeze the choices on open: a refresh can reorder or remove the selected worker.
type yankMenu struct {
	worker string
	items  []yankItem
	ips    []string
	index  int
}

func workerIPs(row fleet.Row) []string {
	var ips []string
	seen := make(map[netip.Addr]bool)
	add := func(host string) {
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return
		}
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || seen[ip] {
			return
		}
		seen[ip] = true
		ips = append(ips, ip.String())
	}
	for _, endpoint := range row.Endpoints {
		u, err := url.Parse(endpoint)
		// longnet addresses belong to the relay, not necessarily the worker.
		if err == nil && (u.Scheme == "tcp" || u.Scheme == "tailscale") {
			add(u.Hostname())
		}
	}
	host := row.SSHHost
	if _, h, ok := strings.Cut(host, "@"); ok {
		host = h
	}
	add(strings.Trim(host, "[]"))
	return ips
}

func (m *Model) openYank() {
	row, ok := m.selectedRow()
	if !ok {
		m.setStatus("warn", "select a worker to copy")
		return
	}
	y := yankMenu{worker: row.Name, ips: workerIPs(row)}
	y.items = []yankItem{{"y", "Details", m.detailText()}}
	if row.InHub && row.State != "revoked" && companion.ValidWorkerName(row.Name) == nil {
		alias := companion.ScopedAlias(m.aliasHub(), row.Name)
		y.items = append(y.items, yankItem{"c", "SSH config (no host key fetch)", ""}, yankItem{"a", "SSH alias", alias})
	}
	y.items = append(y.items, yankItem{"n", "Worker name", row.Name})
	ip := yankItem{"i", "IP address (unavailable)", ""}
	if len(y.ips) == 1 {
		ip.label, ip.text = "IP address", y.ips[0]
	} else if len(y.ips) > 1 {
		ip.label = fmt.Sprintf("IP address (%d choices)…", len(y.ips))
	}
	y.items = append(y.items, ip)
	m.overlay, m.yankMenu = "yank", y
}

func (m *Model) closeYank() {
	m.overlay, m.yankMenu = "", yankMenu{}
}

func (y *yankMenu) move(delta int) {
	y.index = max(0, min(len(y.items)-1, y.index+delta))
}

func (m *Model) yankKey(k string) tea.Cmd {
	switch k {
	case "esc", "q":
		m.closeYank()
	case "j", "down":
		m.yankMenu.move(1)
	case "k", "up":
		m.yankMenu.move(-1)
	case "enter":
		return m.chooseYank(m.yankMenu.index)
	default:
		for i, item := range m.yankMenu.items {
			if k != "" && k == item.key {
				return m.chooseYank(i)
			}
		}
	}
	return nil
}

func (m *Model) chooseYank(i int) tea.Cmd {
	y := m.yankMenu
	item := y.items[i]
	if item.key == "i" && len(y.ips) > 1 {
		choices := yankMenu{worker: y.worker}
		for j, ip := range y.ips {
			key := ""
			if j < 9 {
				key = fmt.Sprint(j + 1)
			}
			choices.items = append(choices.items, yankItem{key, "IP address", ip})
		}
		m.yankMenu = choices
		return nil
	}
	m.closeYank()
	if item.key == "c" {
		return m.exportSSHConfig(y.worker)
	}
	if item.key == "i" && item.text == "" {
		m.setStatus("warn", "no worker IP available for "+y.worker)
		return nil
	}
	return m.copyText(item.label, item.text)
}

type sshConfigMsg struct {
	gen          uint64
	worker, text string
	err          error
}

func (m *Model) exportSSHConfig(worker string) tea.Cmd {
	m.copyGen++
	gen, ctx, client, hubID := m.copyGen, m.opts.Ctx, m.client, m.aliasHub()
	m.setStatus("pending", "exporting SSH config for "+worker+"…")
	return func() tea.Msg {
		out, err := client.Run(ctx, 10*time.Second, nil, "ssh-config", "--no-fetch", worker)
		if err == nil && hubID != "" {
			out, err = companion.ScopeAliases(out, hubID, client.ConfigDir)
		}
		if err == nil {
			hosts := companion.AliasHosts(out)
			if len(hosts) != 1 || hosts[0] != companion.ScopedAlias(hubID, worker) {
				err = fmt.Errorf("expected one Host entry for %s", worker)
			}
		}
		return sshConfigMsg{gen, worker, string(out), err}
	}
}

func (m *Model) layoutYank(l *layout) {
	y := m.yankMenu
	m.layoutChoices(l, y.index, len(y.items), func(i int) string {
		item := y.items[i]
		line := item.label
		if item.key != "y" && item.text != "" {
			line += "  " + item.text
		}
		return fmt.Sprintf("  %-2s %s", item.key, line)
	})
}

func (m *Model) layoutChoices(l *layout, index, count int, label func(int) string) {
	w, h := min(l.w-2, 66), min(l.h-2, count+2)
	l.modal = theme.Rect{X: (l.w - w) / 2, Y: (l.h - h) / 2, W: w, H: h}
	l.zones = []zone{{r: l.modal, kind: zModal}}
	rows := max(0, h-2)
	off := max(0, min(index-rows/2, count-rows))
	for i := off; i < min(count, off+rows); i++ {
		line := label(i)
		if i == index {
			line = m.th.Accent.Render("›" + line[1:])
		}
		l.modalLines = append(l.modalLines, line)
		l.zones = append(l.zones, zone{r: theme.Rect{X: l.modal.X + 1, Y: l.modal.Y + 1 + i - off, W: w - 2, H: 1}, kind: zButton, i: i})
	}
}

func (m *Model) yankBox(l layout) []string {
	return m.th.Box(l.modalLines, l.modal.W, l.modal.H, theme.BoxOpts{Title: "Copy · " + m.yankMenu.worker, Footer: "j/k select · Enter copy · Esc cancel", Focused: true})
}
