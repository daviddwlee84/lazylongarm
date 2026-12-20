package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/fleet"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

type usersMsg struct {
	gen  uint64
	list longarm.UserList
	err  error
}

func (m *Model) isAdmin() bool { return m.hub != nil && m.whoami != nil && m.whoami.Role == "admin" }

func (m *Model) loadUsers() tea.Cmd {
	if m.tab != tabUsers || !m.isAdmin() || m.usersPending {
		return nil
	}
	m.usersPending = true
	m.usersGen++
	gen, c, ctx := m.usersGen, m.client, m.opts.Ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		list, err := c.AdminUsers(ctx)
		return usersMsg{gen, list, err}
	}
}

func (m *Model) clearUsers() {
	m.usersGen++
	m.usersPending = false
	m.users = longarm.UserList{}
	m.usersErr = ""
	m.usersLoaded = false
	m.selected[tabUsers] = ""
}

func (m *Model) userActions() []action {
	u, ok := m.users.Find(m.selected[tabUsers])
	ready := m.isAdmin() && m.usersLoaded && !m.toolBusy && m.usersErr == ""
	return []action{
		{"invite", "invite user", []string{"a"}, ready, func() tea.Cmd { return m.runTool("Invite user", "user", "invite") }},
		{"sharing", "edit sharing", []string{"e"}, ready && ok, func() tea.Cmd {
			return m.runTool("Edit sharing", "user", "set", u.Name, fmt.Sprintf("--can-share=%t", !u.CanShare))
		}},
		{"pair", "pair device", []string{"p"}, ready && ok && !u.Disabled, func() tea.Cmd { return m.runTool("Pair device", "user", "pair", u.Name) }},
		{"details", "details", []string{"enter"}, ok, func() tea.Cmd { m.focusDetail = true; return nil }},
	}
}

func (m *Model) usersList(l layout) (string, []string) {
	t := m.th
	title := "Users"
	switch {
	case m.hub == nil:
		return title, []string{"", "No hub configured."}
	case m.whoami == nil:
		return title, []string{"", "Checking identity…"}
	case !m.isAdmin():
		return title, []string{"", "User management requires an admin.", "Use Fleet to share your own workers."}
	case m.usersErr != "":
		return title, []string{"", t.Err.Render(m.usersErr), "Press r to retry."}
	case !m.usersLoaded:
		return title, []string{"", "Loading users…"}
	case len(m.users.Users) == 0:
		return title, []string{"", "No users yet. Press a to invite."}
	}
	w := l.list.Inner().W
	nw := max(7, min(17, w-29))
	lines := []string{t.Muted.Render("  " + pad("USER", nw) + " STATE     DEV WORK SHARE")}
	for i := l.listOff; i < min(len(m.users.Users), l.listOff+l.listRows); i++ {
		u := m.users.Users[i]
		p := m.painter(u.Name == m.selected[tabUsers])
		state, style := "active", t.OK
		if u.Disabled {
			state, style = "disabled", t.Warn
		}
		row := p.gutter() + p.r(t.Text, " "+pad(clip(u.Name, nw), nw)+" ") + p.r(style, pad(state, 8)) + p.r(t.Text, fmt.Sprintf(" %3d %4d %s", u.DeviceCount, u.WorkerCount, yesNo(u.CanShare)))
		lines = append(lines, p.fill(row, w))
	}
	return title, lines
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func (m *Model) userDetails() []string {
	if !m.isAdmin() {
		if m.whoami == nil {
			return nil
		}
		hint := "Ask an admin to enable sharing."
		if m.whoami.CanShare {
			hint = "Fleet · w share · W unshare"
		}
		return []string{m.kv("user", m.whoami.User), m.kv("can share", yesNo(m.whoami.CanShare)), "", "Only the owner may share a worker.", "Sharing gives no reverse grant.", hint}
	}
	if !m.usersLoaded {
		return nil
	}
	lines := []string{m.kv("separation", yesNo(m.users.Tenancy))}
	if m.refreshErr != "" || m.lastOK.IsZero() {
		lines = append(lines, m.kv("fleet", "unknown"))
	} else {
		count := 0
		for _, r := range m.rows {
			if r.InHub && r.Owner == "" && r.State != "revoked" && r.State != "pending" {
				count++
			}
		}
		lines = append(lines, m.kv("fleet", fmt.Sprintf("%d usable by everyone", count)))
	}
	if u, ok := m.users.Find(m.selected[tabUsers]); ok {
		lines = append(lines, "", m.th.Bold.Render(u.Name),
			m.kv("devices", fmt.Sprint(u.DeviceCount)),
			m.kv("workers", fmt.Sprint(u.WorkerCount)),
			m.kv("panel", yesNo(u.Panel)),
			m.kv("can share", yesNo(u.CanShare)),
			m.kv("teams", strings.Join(u.Teams, ", ")))
		if u.DeviceCount == 0 {
			lines = append(lines, "", m.th.Warn.Render("Wait for the first client before sharing."), "An early grant blocks the first join code.")
		} else {
			lines = append(lines, "", "Next client: press p to pair", "Approve at /link as "+u.Name+".")
			if !u.Panel {
				lines = append(lines, "No user panel login listed.", "Check sign-in options before pairing.")
			}
		}
		if u.Name != m.whoami.User && m.refreshErr == "" && !m.lastOK.IsZero() {
			var names []string
			for _, r := range m.rows {
				if r.InHub && r.Owner == m.whoami.User && r.State != "revoked" && r.Shares != nil && slices.Contains(r.Shares.Users, u.Name) {
					names = append(names, r.Name)
				}
			}
			lines = append(lines, "", m.th.Accent.Render("My direct grants to "+u.Name))
			if len(names) == 0 {
				names = []string{"None"}
			}
			lines = append(lines, names...)
		}
	}
	return append(lines, "", "Admin certificates can share owned", "workers even with this flag off.", "", "Can share allows grants to users,", "teams or everyone.", "New owned workers start private.", "Manage individual grants in Fleet.")
}

func (m *Model) workerAccess(r fleet.Row) string {
	switch {
	case !r.InHub || r.State == "revoked" || r.State == "pending":
		return "—"
	case r.Owner == "":
		return "Fleet"
	case m.whoami == nil:
		return "unknown"
	case m.whoami.User != r.Owner:
		return "Shared with me"
	case r.Shares.String() != "":
		return "Shared by me → " + r.Shares.String()
	default:
		return "Mine"
	}
}
