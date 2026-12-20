package tui

import (
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"strings"
	"testing"
)

func TestUsersAccessAndRefresh(t *testing.T) {
	m := demoModel(false, 120, 33)
	m.whoami = &longarm.WhoAmI{User: "alice", Role: "client"}
	if _, cmd := m.Update(key("5")); cmd != nil || m.tab != tabUsers || m.userActions()[0].enabled {
		t.Fatal("client can manage users")
	}
	if _, cmd := m.Update(whoamiMsg{gen: m.clientGen, w: &longarm.WhoAmI{User: "alice", Role: "admin"}}); cmd == nil {
		t.Fatal("no user load")
	}
	result := usersMsg{gen: m.usersGen, list: longarm.UserList{Tenancy: true, Users: []longarm.User{{Name: "alice", DeviceCount: 1}, {Name: "bob", CanShare: true}}}}
	m.Update(result)
	if !strings.Contains(m.View().Content, "Next client") {
		t.Fatal(m.View().Content)
	}
	m.Update(key("down"))
	if !strings.Contains(m.View().Content, "first join code") {
		t.Fatal(m.View().Content)
	}
	if m.selected[tabUsers] != "bob" || !m.userActions()[1].enabled || !strings.Contains(m.View().Content, "bob") {
		t.Fatal(m.View().Content)
	}
	if args := m.toolArgs([]string{"user", "invite"}); strings.Join(args, " ") != "--hub hub-1 user invite" {
		t.Fatal(args)
	}
	m.clearUsers()
	m.Update(result)
	if len(m.users.Users) > 0 {
		t.Fatal("stale user result after hub switch")
	}
}

func TestWorkerSharingDetails(t *testing.T) {
	m := demoModel(false, 120, 33)
	m.whoami = &longarm.WhoAmI{User: "alice", Role: "client"}
	row := m.rows[0]
	row.InHub = true
	row.Owner = "alice"
	row.State = "online"
	row.Shares = &longarm.WorkerShares{Users: []string{"bob"}}
	if !strings.Contains(m.workerAccess(row), "Shared by me → bob") {
		t.Fatal(m.workerAccess(row))
	}
	row.Owner = "bob"
	if m.workerAccess(row) != "Shared with me" {
		t.Fatal(m.workerAccess(row))
	}
	row.Owner = ""
	if m.workerAccess(row) != "Fleet" {
		t.Fatal(m.workerAccess(row))
	}
}
