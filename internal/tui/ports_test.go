package tui

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/daviddwlee84/lazylongarm/internal/forward"
)

func TestPortsTab(t *testing.T) {
	m := demoModel(false, 120, 32)
	m.opts.RunCommand = func(context.Context, []string, io.Reader, io.Writer, io.Writer) (string, error) { return "", nil }
	opened := ""
	m.opts.OpenURL = func(u string) error { opened = u; return nil }

	if !strings.Contains(m.tabLabel(tabPorts), "Ports (2 up)") {
		t.Fatalf("tab label %q", m.tabLabel(tabPorts))
	}
	m.Update(key("4"))
	view := ansi.Strip(viewText(m))
	for _, want := range []string{"grafana", "postgres", "gpu-01:8888", "ad-hoc", "HTTP 200 · Grafana", "longarm forward --bg build-box 3000 3000", "lazylongarm forward up grafana"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view lacks %q:\n%s", want, view)
		}
	}

	// grafana (up): open, stop; not start/save.
	got := enabledActions(m)
	for _, id := range []string{"open", "down", "add", "remove", "up-all", "edit", "config"} {
		if _, ok := got[id]; !ok {
			t.Errorf("grafana: %s not enabled: %v", id, got)
		}
	}
	for _, id := range []string{"up", "save"} {
		if _, ok := got[id]; ok {
			t.Errorf("grafana: %s enabled", id)
		}
	}
	m.Update(key("o"))
	if opened != "http://127.0.0.1:3000/" {
		t.Fatalf("opened %q", opened)
	}

	// postgres (down): start, not stop/open.
	m.Update(key("j"))
	if r, _ := m.selectedFwd(); r.Name != "postgres" || r.State != forward.StateDown {
		t.Fatalf("selected %+v", r)
	}
	got = enabledActions(m)
	if _, ok := got["up"]; !ok {
		t.Errorf("postgres: start not enabled: %v", got)
	}
	if _, ok := got["down"]; ok {
		t.Errorf("postgres: stop enabled")
	}

	// The ad-hoc one: save hands its values to the form.
	m.Update(key("j"))
	got = enabledActions(m)
	if _, ok := got["save"]; !ok {
		t.Fatalf("ad-hoc: save not enabled: %v", got)
	}
	for _, id := range []string{"remove", "edit"} {
		if _, ok := got[id]; ok {
			t.Fatalf("ad-hoc: %s enabled", id)
		}
	}
	r, _ := m.selectedFwd()
	if got := strings.Join(saveFwdArgs(r), " "); got != "forward start --interactive gpu-01 8888 8888" {
		t.Fatalf("save args %q", got)
	}
	m.Update(key("S"))
	if !m.toolBusy || !strings.Contains(m.status, "Save forward") {
		t.Fatalf("save did not hand off: busy=%v %q", m.toolBusy, m.status)
	}

	// Edit hands the profile to the form; E opens the editor without a pause.
	m.toolBusy = false
	m.Update(key("g"))
	m.Update(key("g"))
	var ran []string
	m.opts.RunCommand = func(_ context.Context, args []string, _ io.Reader, _, _ io.Writer) (string, error) {
		ran = args
		return "", nil
	}
	m.Update(key("e"))
	if !m.toolBusy || !strings.Contains(m.status, "Edit grafana") {
		t.Fatalf("edit did not hand off: busy=%v %q", m.toolBusy, m.status)
	}
	m.toolBusy = false
	cmd := m.runEditor("Edit config", "settings", "edit")
	if cmd == nil {
		t.Fatal("runEditor returned nil")
	}
	task := &terminalTask{ctx: context.Background(), args: []string{"settings", "edit"}, run: m.opts.RunCommand, quiet: true, in: strings.NewReader(""), out: io.Discard, errOut: io.Discard}
	if err := task.Run(); err != nil || strings.Join(ran, " ") != "settings edit" {
		t.Fatalf("quiet task: %v %v", err, ran)
	}

	// Delete asks first.
	m.toolBusy = false
	m.Update(key("X"))
	if m.overlay != "confirm" || !strings.Contains(m.confirm.body, "is running and is stopped first") {
		t.Fatalf("overlay %q %+v", m.overlay, m.confirm)
	}
}

func TestFleetForwardJumpsToPorts(t *testing.T) {
	m := fleetModel(t)
	m.selected[tabFleet] = "live"
	if _, ok := enabledActions(m)["forward"]; !ok {
		t.Fatal("forward not enabled on a live worker")
	}
	m.Update(key("f"))
	if !m.jumpPorts || !strings.Contains(m.status, "Forward from live") {
		t.Fatalf("jump=%v %q", m.jumpPorts, m.status)
	}
	m.Update(toolDoneMsg{label: "Forward from live"})
	if m.tab != tabPorts {
		t.Fatalf("tab %d", m.tab)
	}
}

func TestPortsEmptyStateExplainsKeys(t *testing.T) {
	m := newModel()
	m.Update(key("4"))
	view := ansi.Strip(viewText(m))
	if !strings.Contains(view, "No forwards.") || !strings.Contains(view, "Press a to forward a worker port") {
		t.Fatalf("%s", view)
	}
}
