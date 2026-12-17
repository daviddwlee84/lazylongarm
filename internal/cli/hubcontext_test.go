package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
)

func TestMultiHubClient(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("PATH", root)
	t.Setenv("LAZYLONGARM_HUB", "")
	t.Setenv("LONGARM_CONFIG_DIR", filepath.Join(root, "unused"))
	path := filepath.Join(root, "config.toml")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write(path, "")
	write(filepath.Join(root, "longarm"), `#!/bin/sh
printf '%s' "$LONGARM_CONFIG_DIR" > "$HOME/client-used"
case "$*" in
 'version --json') printf '{"version":"test"}' ;;
 'worker ls --json') printf '{"nodes":[{"name":"build","role":"worker"}]}' ;;
 *) exit 1 ;;
esac
`)
	call := func(wantOK bool, args ...string) string {
		t.Helper()
		code, out, diagnostic := run(t, false, append([]string{"--config", path}, args...)...)
		if (code == 0) != wantOK {
			t.Fatalf("%v: code %d, %s %s", args, code, out, diagnostic)
		}
		return out + diagnostic
	}
	dirs := map[string]string{}
	for _, id := range []string{"home", "team"} {
		dir := sshClientFixture(t)
		dirs[id] = dir
		write(filepath.Join(dir, "hub.toml"), fmt.Sprintf(`address="%s.example.com:7443"`, id))
		call(true, "hub", "import", "--id", id, "--longarm-config-dir", dir, "--yes")
	}
	write(path, read(path)+`
[[targets]]
id="first"
worker_name="build"
ssh_host="home-box"
[[targets]]
id="second"
hub="team"
worker_name="build"
ssh_host="team-box"
[[forwards]]
name="web"
worker="build"
remote="8000"
`)
	before := read(path)
	check := func(id string, args ...string) {
		t.Helper()
		out := call(true, args...)
		if got := read(filepath.Join(root, "client-used")); got != dirs[id] || !strings.Contains(out, id+"-box") || strings.Count(out, "-box") != 1 || strings.Contains(out, "hub_error") {
			t.Fatalf("%v: got dir %s, output %s", args, got, out)
		}
	}
	check("home", "worker", "ls", "--json")
	t.Setenv("LAZYLONGARM_HUB", "team")
	check("team", "worker", "ls")
	check("home", "worker", "ls", "--hub", "home")
	check("home", "--hub", "home", "worker", "ls")
	if got := call(true, "hub", "list"); !strings.Contains(got, "team (active)") || !strings.Contains(got, "home (default)") {
		t.Fatal(got)
	}
	call(false, "worker", "ls", "--hub", "unknown")
	call(false, "hub", "use", "team")
	if out := call(true, "hub", "use", "team", "--dry-run"); !strings.Contains(out, "target first") || !strings.Contains(out, "forward web") {
		t.Fatal(out)
	}
	if read(path) != before {
		t.Fatal("temporary selection or preview wrote config")
	}
	call(true, "hub", "use", "team", "--yes", "--json")
	t.Setenv("LAZYLONGARM_HUB", "")
	check("team", "worker", "ls")
	cfg, err := config.Load(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ActiveHub != "" || cfg.DefaultHub != "team" || cfg.Targets[0].Hub != "home" || cfg.Forwards[0].Hub != "home" || len(cfg.ScopedForwards()) != 0 {
		t.Fatal("default switch changed ownership")
	}
	if err := cfg.UpsertTarget(config.Target{ID: "first", Hub: "team"}); err == nil {
		t.Fatal("replaced a target belonging to another hub")
	}
	if _, ok := cfg.TargetByHost("home-box"); ok {
		t.Fatal("cross-hub target lookup")
	}
	ch, err := previewDefault(cfg, "home")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Targets[1].Hub = ""
	if err := ch.apply(cfg); err == nil {
		t.Fatal("accepted stale review")
	}
	write(filepath.Join(dirs["team"], "hub.toml"), `address="wrong.example.com:7443"`)
	call(false, "worker", "ls")
	if !strings.Contains(call(true, "hub", "list", "--json"), "problem") {
		t.Fatal("list hid membership mismatch")
	}
	check("home", "worker", "ls", "--hub", "home")
	cfg.Hubs[0].ConfigDir = dirs["team"]
	if err := hubshare.SelectClient(cfg, "home"); err == nil || !strings.Contains(err.Error(), "shares") {
		t.Fatalf("shared client: %v", err)
	}
	cfg.Hubs[0].ConfigDir = dirs["home"]
	cfg.Hubs[0].CAFingerprint = cfg.Hubs[1].CAFingerprint
	if err := hubshare.SelectClient(cfg, "home"); err == nil || !strings.Contains(err.Error(), "CA") {
		t.Fatalf("wrong CA: %v", err)
	}
}
