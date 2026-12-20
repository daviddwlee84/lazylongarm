package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/config"
)

func TestClientProfiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("PATH", root)
	t.Setenv("LAZYLONGARM_PROFILE", "")
	t.Setenv("LAZYLONGARM_HUB", "")
	path := filepath.Join(root, "config.toml")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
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
	call := func(ok bool, args ...string) string {
		t.Helper()
		code, out, diag := run(t, false, append([]string{"--config", path}, args...)...)
		if (code == 0) != ok {
			t.Fatalf("%v: code %d %s %s", args, code, out, diag)
		}
		return out + diag
	}
	write(filepath.Join(root, "longarm"), `#!/bin/sh
printf '%s' "$LONGARM_CONFIG_DIR" > "$HOME/used"
case "$*" in
 'whoami --json') echo '{"name":"laptop","user":"alice","role":"client"}' ;;
 'version --json') echo '{"version":"test"}' ;;
 'worker ls --json') echo '{"nodes":[]}' ;;
 *) exit 1 ;;
esac`)
	dirs := []string{}
	for _, name := range []string{"longarm", "longarm-alt", "longarm-team"} {
		dir := filepath.Join(root, ".config", name)
		if err := os.MkdirAll(filepath.Join(dir, "tls"), 0700); err != nil {
			t.Fatal(err)
		}
		ca := read(filepath.Join(sshClientFixture(t), "tls", "ca.crt"))
		write(filepath.Join(dir, "tls", "node.crt"), ca)
		addr := "hub.example.com:7443"
		if name == "longarm-alt" {
			ca = read(filepath.Join(dirs[0], "tls", "ca.crt"))
		}
		if name == "longarm-team" {
			addr = "team.example.com:7443"
		}
		write(filepath.Join(dir, "tls", "ca.crt"), ca)
		write(filepath.Join(dir, "hub.toml"), "address='"+addr+"'")
		dirs = append(dirs, dir)
	}
	t.Setenv("LONGARM_CONFIG_DIR", dirs[0])
	write(path, `[[hubs]]
id="existing"
address="hub.example.com:7443"
mode="public"
ssh_host="control"
`)
	if s := call(true, "profile", "discover", "--json"); strings.Count(s, "config_dir") != 3 {
		t.Fatal(s)
	}
	if _, err := os.Stat(filepath.Join(root, "used")); !os.IsNotExist(err) {
		t.Fatal("discovery ran longarm")
	}
	for i, name := range []string{"home", "alt", "team"} {
		call(true, "profile", "add", name, "--longarm-config-dir", dirs[i], "--yes", "--json")
	}
	call(false, "profile", "add", "home", "--longarm-config-dir", dirs[1], "--yes")
	call(false, "profile", "add", "alt", "--longarm-config-dir", dirs[0], "--yes")
	if s := call(false, "--profile", "home", "mount", "open", "--profile", "reports", "--dry-run"); !strings.Contains(s, `no mount profile "reports"`) {
		t.Fatal(s)
	}
	if s := call(false, "--profile", "missing", "mount", "open", "--profile", "reports", "--dry-run"); !strings.Contains(s, "unknown client profile") {
		t.Fatal(s)
	}
	before := read(path)
	if s := call(true, "profile", "ls", "--json"); strings.Count(s, "alice") != 3 || strings.Contains(s, "public_key") {
		t.Fatal(s)
	}
	check := func(i int, args ...string) {
		t.Helper()
		call(true, args...)
		if got := read(filepath.Join(root, "used")); got != dirs[i] {
			t.Fatalf("%v used %s", args, got)
		}
	}
	check(0, "worker", "ls")
	t.Setenv("LAZYLONGARM_PROFILE", "team")
	check(2, "worker", "ls")
	check(0, "--profile", "home", "worker", "ls")
	check(1, "worker", "ls", "--profile=alt")
	check(0, "worker", "ls", "--hub", "existing")
	call(false, "--profile", "unknown", "worker", "ls")
	call(false, "--profile", "home", "worker", "ls", "--hub", "alt")
	t.Setenv("LAZYLONGARM_PROFILE", "")
	call(true, "profile", "use", "alt", "--dry-run")
	if read(path) != before {
		t.Fatal("temporary selection changed saved settings")
	}
	call(true, "profile", "use", "alt", "--yes")
	check(1, "worker", "ls")
	cfg, err := config.Load(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hubs[0].SSHHost != "control" || cfg.Hubs[1].SSHHost != "" || cfg.ProfileID("home") != "existing" || cfg.DefaultID() != "alt" {
		t.Fatal("profile registration changed ownership")
	}
	write(filepath.Join(dirs[1], "tls", "node.crt"), read(filepath.Join(dirs[0], "tls", "node.crt")))
	if s := call(false, "worker", "ls"); !strings.Contains(s, "client key changed") {
		t.Fatal(s)
	}
	check(0, "--profile", "home", "worker", "ls")
}
