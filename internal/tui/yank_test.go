package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/fleet"
)

func TestWorkerIPs(t *testing.T) {
	r := fleet.Row{Endpoints: []string{"longnet://192.0.2.5:7701?name=w1", "tcp://127.0.0.1:7701", "tcp://[::]:7701", "tcp://host.example.com:7701"}}
	if got := workerIPs(r); len(got) != 0 {
		t.Fatalf("not worker IPs: %v", got)
	}
	r.Endpoints = append(r.Endpoints, "tcp://192.0.2.1:7701", "tailscale://[2001:db8::1]:7701", "tcp://[::ffff:192.0.2.1]:1234")
	r.SSHHost = "user@192.0.2.2"
	if got := workerIPs(r); !slices.Equal(got, []string{"192.0.2.1", "2001:db8::1", "192.0.2.2"}) {
		t.Fatalf("IPs: %v", got)
	}
}

func TestFleetYankSnapshot(t *testing.T) {
	m := newModel()
	var copied string
	m.opts.Clipboard = func(text string) error { copied = text; return nil }
	n := nodes("worker-1")
	n[0].Endpoints = []string{"tcp://192.0.2.1:7701", "tcp://[2001:db8::1]:7701"}
	m.Update(refreshMsg{gen: m.refreshGen, nodes: n})
	m.Update(key("y"))
	m.Update(refreshMsg{gen: m.refreshGen, nodes: nodes("worker-2")})
	m.Update(key("i"))
	if !strings.Contains(viewText(m), "2001:db8::1") || !strings.Contains(viewText(m), "worker-1") {
		t.Fatal(viewText(m))
	}
	m.Update(key("j"))
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("no copy command")
	}
	for _, c := range cmd().(tea.BatchMsg) {
		c()
	}
	if copied != "2001:db8::1" || m.overlay != "" {
		t.Fatalf("copied %q, overlay %q", copied, m.overlay)
	}
	m.Update(key("y"))
	if _, cmd := m.Update(key("i")); cmd != nil || m.statusKind != "warn" {
		t.Fatal("missing IP should not copy")
	}
}

func TestYankConfigLateOrFailed(t *testing.T) {
	m := newModel()
	m.Update(refreshMsg{gen: m.refreshGen, nodes: nodes("worker-1")})
	m.Update(key("y"))
	_, export := m.Update(key("c"))
	if export == nil {
		t.Fatal("no config export")
	}
	gen := m.copyGen
	if _, cmd := m.Update(sshConfigMsg{gen: gen, err: errString("unavailable")}); cmd != nil || m.statusKind != "err" {
		t.Fatal("failed export should not copy")
	}
	m.Update(key("y"))
	m.Update(key("n"))
	if _, cmd := m.Update(sshConfigMsg{gen: gen, text: "late"}); cmd != nil {
		t.Fatal("late export overwrote name")
	}
}
