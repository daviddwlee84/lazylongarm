package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

func TestForwardHubScope(t *testing.T) {
	fakeLongarm(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	src := fmt.Sprintf(`default_hub = "personal"
[[hubs]]
id = "personal"
mode = "private"
address = "personal.example.com:7443"
config_dir = %q
[[hubs]]
id = "team"
mode = "private"
address = "team.example.com:7443"
config_dir = %q
[[forwards]]
name = "solo"
worker = "w1"
remote = "8001"
[[forwards]]
name = "shared"
worker = "w1"
remote = "8002"
hub = "team"
`, t.TempDir(), t.TempDir())
	if err := os.WriteFile(cfgPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func() *config.Config {
		t.Helper()
		c, err := config.Load(cfgPath, true)
		if err != nil {
			t.Fatal(err)
		}
		c.ActiveHub = "team"
		return c
	}
	// Exercise each leaf with a previously selected client; no hub login.
	run := func(wantOK bool, args ...string) string {
		t.Helper()
		root, o := New(Dependencies{})
		o.cfg = load()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"forward", "--json"}, args...))
		if err := root.ExecuteContext(context.Background()); (err == nil) != wantOK {
			t.Fatalf("%v: %v, output %s", args, err, out.String())
		}
		return out.String()
	}
	if out := run(true, "ls"); strings.Contains(out, "solo") || !strings.Contains(out, "shared") {
		t.Fatalf("wrong hub's profiles: %s", out)
	}
	run(false, "up", "--wait-daemon", "1s")
	run(false, "up", "solo", "--dry-run")
	run(false, "rm", "solo", "--keep-running")
	run(false, "edit", "solo", "--name", "wrong-hub")
	run(false, "open", "solo")
	run(false, "start", "w1", "9001", "--save", "solo")
	run(false, "start", "w1", "8001", "--save", "new")
	if b, err := os.ReadFile(cfgPath); err != nil || string(b) != src {
		t.Fatalf("foreign profile touched: %v, %s", err, b)
	}
	run(true, "start", "w1", strconv.Itoa(freePort(t)), "--save", "new")
	if f, ok := load().ForwardByName("new"); !ok || f.Hub != "team" {
		t.Fatalf("not pinned to active hub: %+v", f)
	}
	before, fresh := load(), load()
	fresh.DefaultHub = "team"
	if err := checkForwardSnapshot(fresh, before, "solo"); !errors.Is(err, config.ErrConflict) {
		t.Fatalf("unnoticed implicit hub change: %v", err)
	}
}

func TestDaemonPinsEvenImplicitConfigDir(t *testing.T) {
	home, _ := fakeDaemonEnv(t)
	o := &options{cfg: &config.Config{}}
	h := &config.Hub{ID: "personal"}
	spec, err := o.daemonSpec(h, &longarm.Client{}, true)
	if err != nil || spec.HubID != h.ID {
		t.Fatalf("unbound login service: %+v %v", spec, err)
	}
	legacy := newLoginService("")
	path, err := legacy.DaemonPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.ConfigDir = filepath.Join(home, ".config", "longarm")
	if got := o.daemonService(h); got.DaemonName() != legacy.DaemonName() {
		t.Fatalf("lost the legacy daemon after resolving its default directory: %s", got.DaemonName())
	}
	h.ID, h.ConfigDir = "team", t.TempDir()
	if got := o.daemonService(h); got.Suffix != h.ID {
		t.Fatalf("wrong service for other hub: %s", got.DaemonName())
	}
}
