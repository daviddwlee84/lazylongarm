package tui

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/connection"
	"github.com/daviddwlee84/lazylongarm/internal/forward"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

func testHub(t *testing.T, id string) config.Hub {
	t.Helper()
	h := config.Hub{ID: id, Address: id + ".example.com:7443", ConfigDir: t.TempDir()}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(h.ConfigDir, "tls"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.ConfigDir, "tls", "ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.ConfigDir, "hub.toml"), []byte(`address = "`+h.Address+`"`), 0600); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHubPickerIsolatesTheDashboardAndHandoffs(t *testing.T) {
	a, b := testHub(t, "personal"), testHub(t, "team")
	cfg := &config.Config{DefaultHub: a.ID, ActiveHub: a.ID, Hubs: []config.Hub{a, b}}
	m := New(Options{Config: cfg})
	m.Update(refreshMsg{nodes: nodes("build")})
	m.users = longarm.UserList{Users: []longarm.User{{Name: "old"}}}
	m.logs["same"] = logState{text: "old"}
	m.execOut["build"] = "old"
	m.Update(key("H"))
	if m.overlay != "hubs" || !strings.Contains(viewText(m), "personal  [current]  [default]") {
		t.Fatal(viewText(m))
	}
	m.Update(key("j"))
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || m.hub.ID != b.ID || m.client.ConfigDir != b.ConfigDir || m.cfg.DefaultHub != a.ID || cfg.ActiveHub != a.ID || m.overlay != "" {
		t.Fatalf("did not switch temporarily: %s", viewText(m))
	}
	// Messages still in flight on the old hub, with the same worker and job IDs.
	for _, msg := range []tea.Msg{
		refreshMsg{nodes: nodes("build")}, whoamiMsg{w: &longarm.WhoAmI{Role: "admin"}},
		logMsg{id: "same", text: "old"}, execMsg{worker: "build", out: "old"},
		fwdListMsg{rows: []forward.Row{{Name: "old"}}}, fwdProbeMsg{id: "old"},
		hubStatusMsg{doctor: []longarm.DoctorCheck{{}}}, sshConfigMsg{text: "old"},
	} {
		m.Update(msg)
	}
	if m.whoami != nil || m.selected[tabFleet] != "" || len(m.users.Users)+len(m.rows)+len(m.logs)+len(m.execOut)+len(m.fwd)+len(m.fwdHTTP)+len(m.doctor) != 0 {
		t.Fatal("stale messages affected the new hub")
	}
	m.Update(refreshMsg{gen: m.refreshGen, nodes: nodes("build")})
	m.Update(key("y"))
	if !strings.Contains(viewText(m), "longarm-team-build") {
		t.Fatal(viewText(m))
	}
	m.Update(key("esc"))
	for _, args := range [][]string{{"user", "invite"}, {"worker", "share", "build"}, {"worker", "add"}, {"job", "run"}, {"companion", "ssh-config", "build"}, {"mount", "open", "build", "--interactive"}, {"forward", "start"}, {"hub", "panel-user"}} {
		if got := m.toolArgs(args); !slices.Equal(got, append([]string{"--hub", "team"}, args...)) {
			t.Errorf("bad handoff %v", got)
		}
	}
	for _, args := range [][]string{{"settings", "edit"}, {"hub", "use", "team"}, {"hub", "setup"}, {"companion", "ssh-config", "--hub", "team", "build"}} {
		if got := m.toolArgs(args); !slices.Equal(got, args) {
			t.Errorf("unexpected override %v", got)
		}
	}
	fresh := *cfg
	fresh.ActiveHub = ""
	if err := m.reloadClient(&fresh); err != nil || m.hub.ID != b.ID {
		t.Fatalf("lost session ID on reload: %v", err)
	}
}

func TestHubPickerBlocksBusyAndInvalidSwitches(t *testing.T) {
	m := New(Options{Config: &config.Config{Hubs: []config.Hub{testHub(t, "personal"), testHub(t, "team")}}})
	m.panel = &connection.Tunnel{}
	m.Update(key("H"))
	if m.overlay != "" || !strings.Contains(m.status, "tunnel") {
		t.Fatal(m.status)
	}
	m.panel = nil
	m.mutations = 1
	m.Update(key("H"))
	if m.overlay != "" || !strings.Contains(m.status, "operation") {
		t.Fatal(m.status)
	}
	m.mutations = 0
	m.cfg.Hubs[1].Address = "other.example.com:7443"
	m.Update(key("H"))
	m.Update(key("j"))
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.hub.ID != "personal" || m.statusKind != "err" {
		t.Fatalf("invalid switch: %s", m.status)
	}
}

func TestProfilePickerSingleClient(t *testing.T) {
	h := testHub(t, "legacy")
	h.Profile = &config.ClientProfile{Name: "home", User: "alice", Role: "admin"}
	m := New(Options{Config: &config.Config{Hubs: []config.Hub{h}}})
	m.Update(key("H"))
	if m.overlay != "hubs" || !strings.Contains(viewText(m), "alice (admin)") || !strings.Contains(viewText(m), "i import") {
		t.Fatal(viewText(m))
	}
	m.Update(key("esc"))
	m.whoami = &longarm.WhoAmI{Name: "laptop", User: "bob", Role: "client"}
	if !strings.Contains(viewText(m), "bob (client)") {
		t.Fatal(viewText(m))
	}
}
