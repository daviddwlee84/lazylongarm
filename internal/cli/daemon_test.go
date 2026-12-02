package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/loginsvc"
)

// fakeDaemonEnv puts a fake longarm on PATH (daemon status answers from
// $FAKE_DAEMON_UP), and makes login services launchd ones under a temp HOME
// whose launchctl calls are recorded.
func fakeDaemonEnv(t *testing.T) (home string, calls *[]string) {
	t.Helper()
	home = t.TempDir()
	bin := t.TempDir()
	script := `#!/bin/sh
echo "$@" >> "$FAKE_LOG"
case "$*" in
  "daemon status --json")
    if [ -n "$FAKE_DAEMON_UP" ]; then
      echo '{"identity":"admin/laptop","hub":{"address":"hub.example.com:7443","connected":true},"pid":4242,"version":"0.1.42"}'
    else
      echo "longarm: longarm daemon is not running (no x/daemon.addr)" >&2; exit 255
    fi ;;
  "daemon stop"|"daemon start") ;;
  version*) echo '{"version":"0.1.42","features":[]}' ;;
  *) echo "unexpected longarm $*" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "longarm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("FAKE_LOG", filepath.Join(bin, "log"))
	t.Setenv("FAKE_DAEMON_UP", "1")
	rec := &[]string{}
	loaded := map[string]bool{"com.example.longarm": true}
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		*rec = append(*rec, name+" "+strings.Join(args, " "))
		switch args[0] {
		case "print":
			if loaded[filepath.Base(args[1])] {
				return []byte("\tstate = running\n\tpid = 4242\n"), nil
			}
			return nil, os.ErrNotExist
		case "bootout":
			delete(loaded, filepath.Base(args[1]))
		case "bootstrap":
			loaded[strings.TrimSuffix(filepath.Base(args[2]), ".plist")] = true
		}
		return nil, nil
	}
	old := newLoginService
	newLoginService = func(suffix string) loginsvc.Service {
		return loginsvc.Service{GOOS: "darwin", Home: home, UID: 501, Suffix: suffix, Run: run}
	}
	t.Cleanup(func() { newLoginService = old })
	return home, rec
}

func TestDaemonInstallStatusUninstall(t *testing.T) {
	home, calls := fakeDaemonEnv(t)
	agents := filepath.Join(home, "Library", "LaunchAgents")
	_ = os.MkdirAll(agents, 0o755)
	hand := "<array><string>/x/longarm</string><string>daemon</string><string>run</string></array>"
	_ = os.WriteFile(filepath.Join(agents, "com.example.longarm.plist"), []byte(hand), 0o644)

	code, out, errOut := run(t, false, "daemon", "install", "--dry-run")
	if code != 0 || !strings.Contains(out, "Retire other login services") || !strings.Contains(out, "dev.lazylongarm.longarm-daemon.plist") || !strings.Contains(out, "forward up") {
		t.Fatalf("dry-run %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(agents, "dev.lazylongarm.longarm-daemon.plist")); err == nil {
		t.Fatal("dry-run wrote a unit")
	}
	if code, _, errOut := run(t, false, "daemon", "install"); code != 2 || !strings.Contains(errOut, "--yes") {
		t.Fatalf("non-TTY install without --yes: %d %s", code, errOut)
	}
	code, _, errOut = run(t, false, "daemon", "install", "--yes")
	if code != 0 {
		t.Fatalf("install %d\n%s", code, errOut)
	}
	for _, f := range []string{"dev.lazylongarm.longarm-daemon.plist", "dev.lazylongarm.forward-up.plist", "com.example.longarm.plist.disabled-by-lazylongarm"} {
		if _, err := os.Stat(filepath.Join(agents, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	b, _ := os.ReadFile(filepath.Join(agents, "dev.lazylongarm.forward-up.plist"))
	if strings.Contains(string(b), "<string>--config</string>") || !strings.Contains(string(b), "<string>--wait-daemon</string>") {
		t.Errorf("forward-up unit without a config file must not pin a missing --config:\n%s", b)
	}
	log, _ := os.ReadFile(os.Getenv("FAKE_LOG"))
	if !strings.Contains(string(log), "daemon stop") {
		t.Errorf("a daemon running outside the service is stopped first:\n%s", log)
	}
	joined := strings.Join(*calls, "\n")
	for _, want := range []string{"launchctl bootout gui/501/com.example.longarm", "launchctl bootstrap gui/501 " + filepath.Join(agents, "dev.lazylongarm.longarm-daemon.plist")} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in\n%s", want, joined)
		}
	}

	code, out, _ = run(t, false, "daemon", "status", "--json")
	var rep daemonReport
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || !rep.Daemon.Running || !rep.Service.Loaded || !rep.Service.Forwards || len(rep.Foreign) != 0 {
		t.Fatalf("status %d %s", code, out)
	}
	if code, out, _ := run(t, false, "status"); code != 0 || !strings.Contains(out, "daemon   running, pid 4242, hub connected; login service dev.lazylongarm.longarm-daemon (+ forward up)") {
		t.Fatalf("status line: %d\n%s", code, out)
	}

	if code, _, errOut := run(t, false, "daemon", "install", "--no-forwards", "--yes"); code != 0 {
		t.Fatalf("install --no-forwards: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(agents, "dev.lazylongarm.forward-up.plist")); err == nil {
		t.Fatal("--no-forwards keeps an earlier forward-up unit")
	}
	cfg := filepath.Join(home, "ll.toml")
	_ = os.WriteFile(cfg, nil, 0o644)
	if code, _, errOut := run(t, false, "--config", cfg, "daemon", "install", "--yes"); code != 0 {
		t.Fatalf("reinstall: %d %s", code, errOut)
	}
	b, _ = os.ReadFile(filepath.Join(agents, "dev.lazylongarm.forward-up.plist"))
	if !strings.Contains(string(b), "<string>--config</string>\n\t\t<string>"+cfg+"</string>") {
		t.Errorf("an existing config file is pinned:\n%s", b)
	}
	if code, out, _ := run(t, false, "daemon", "restart"); code != 0 || !strings.Contains(out, "login service dev.lazylongarm.longarm-daemon") {
		t.Fatalf("restart: %d %s", code, out)
	}
	if !strings.Contains(strings.Join(*calls, "\n"), "launchctl kickstart -k gui/501/dev.lazylongarm.longarm-daemon") {
		t.Error("restart goes through launchd")
	}

	code, out, _ = run(t, false, "daemon", "uninstall")
	if code != 0 || strings.Count(out, "removed ") != 2 {
		t.Fatalf("uninstall %d %s", code, out)
	}
	if code, out, _ := run(t, false, "daemon", "uninstall"); code != 0 || !strings.Contains(out, "No login service") {
		t.Fatalf("second uninstall %d %s", code, out)
	}
}

func TestDaemonStatusNotRunning(t *testing.T) {
	fakeDaemonEnv(t)
	t.Setenv("FAKE_DAEMON_UP", "")
	code, out, errOut := run(t, false, "daemon", "status")
	if code != 0 || !strings.Contains(out, "not running; no login service") {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
}

func TestForwardUpWaitDaemonNoProfiles(t *testing.T) {
	fakeDaemonEnv(t)
	if code, _, errOut := run(t, false, "forward", "up", "--wait-daemon", "1s"); code != 0 {
		t.Fatalf("at login with no profiles: %d %s", code, errOut)
	}
	if code, _, _ := run(t, false, "forward", "up"); code != 2 {
		t.Fatal("by hand with no profiles stays a usage error")
	}
}
