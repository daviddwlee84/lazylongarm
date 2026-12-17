package loginsvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRun struct {
	calls  []string
	out    map[string]string // command prefix -> output
	fail   map[string]bool
	loaded map[string]bool // launchd labels; nil = not modelled
}

func (f *fakeRun) run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	for k := range f.fail {
		if strings.HasPrefix(line, k) {
			return nil, errors.New(line + ": failed")
		}
	}
	if f.loaded != nil && name == "launchctl" {
		label := ""
		switch args[0] {
		case "print", "bootout":
			label = filepath.Base(args[1])
		case "bootstrap":
			label = strings.TrimSuffix(filepath.Base(args[2]), ".plist")
		}
		switch args[0] {
		case "print":
			if !f.loaded[label] {
				return nil, errors.New("Could not find service")
			}
		case "bootout":
			delete(f.loaded, label)
			return nil, nil
		case "bootstrap":
			f.loaded[label] = true
			return nil, nil
		}
	}
	for k, v := range f.out {
		if strings.HasPrefix(line, k) {
			return []byte(v), nil
		}
	}
	return nil, nil
}

func spec() Spec {
	return Spec{Longarm: "/home/u/.local/bin/longarm", Lazylongarm: "/usr/local/bin/lazylongarm", Forwards: true}
}

func TestLaunchdUnits(t *testing.T) {
	home := t.TempDir()
	s := Service{GOOS: "darwin", Home: home, UID: 501}
	units, err := s.Units(spec())
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 2 || units[0].Name != "dev.lazylongarm.longarm-daemon" || units[1].Name != "dev.lazylongarm.forward-up" {
		t.Fatalf("units: %+v", units)
	}
	if want := filepath.Join(home, "Library", "LaunchAgents", "dev.lazylongarm.longarm-daemon.plist"); units[0].Path != want {
		t.Fatalf("path %s", units[0].Path)
	}
	d := units[0].Content
	for _, want := range []string{
		"<string>/home/u/.local/bin/longarm</string>\n\t\t<string>daemon</string>\n\t\t<string>run</string>",
		"<string>" + filepath.Join(home, ".config", "longarm", "daemon.log") + "</string>",
		"<key>KeepAlive</key>", "<key>RunAtLoad</key>", "<key>PATH</key>\n\t\t<string>/home/u/.local/bin:/usr/local/bin:/usr/bin",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("daemon plist lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "LONGARM_CONFIG_DIR") {
		t.Error("default config dir needs no LONGARM_CONFIG_DIR")
	}
	f := units[1].Content
	if strings.Contains(f, "KeepAlive") || !strings.Contains(f, "<string>forward</string>\n\t\t<string>up</string>\n\t\t<string>--wait-daemon</string>") {
		t.Errorf("forward-up plist:\n%s", f)
	}
	if !runsDaemon(d) || runsDaemon(f) {
		t.Error("runsDaemon must recognise our own daemon plist only")
	}
}

func TestSuffixAndConfigDir(t *testing.T) {
	s := Service{GOOS: "linux", Home: t.TempDir(), Suffix: "hub 2"}
	sp := spec()
	sp.ConfigDir, sp.HubID, sp.AppConfig = "/srv/la conf", "hub 2", "/etc/ll.toml"
	units, err := s.Units(sp)
	if err != nil {
		t.Fatal(err)
	}
	if units[0].Name != "lazylongarm-longarm-daemon-hub-2.service" || units[1].Name != "lazylongarm-forward-up-hub-2.service" {
		t.Fatalf("names %s %s", units[0].Name, units[1].Name)
	}
	d, f := units[0].Content, units[1].Content
	for _, want := range []string{"Restart=always", `Environment="LONGARM_CONFIG_DIR=/srv/la conf"`, `--log-file "/srv/la conf/daemon.log"`, "WantedBy=default.target"} {
		if !strings.Contains(d, want) {
			t.Errorf("daemon unit lacks %q:\n%s", want, d)
		}
	}
	for _, want := range []string{"Type=oneshot", "After=lazylongarm-longarm-daemon-hub-2.service", `--config /etc/ll.toml forward up --wait-daemon 2m --hub "hub 2"`} {
		if !strings.Contains(f, want) {
			t.Errorf("forward unit lacks %q:\n%s", want, f)
		}
	}
	if strings.Contains(f, "LONGARM_CONFIG_DIR") {
		t.Errorf("pinned forward-up must not override other hubs' default directories:\n%s", f)
	}
	if !runsDaemon(d) {
		t.Error("runsDaemon systemd")
	}
}

func TestNoForwardsAndUnsupported(t *testing.T) {
	sp := spec()
	sp.Forwards = false
	units, err := Service{GOOS: "darwin", Home: t.TempDir()}.Units(sp)
	if err != nil || len(units) != 1 {
		t.Fatalf("%v %v", units, err)
	}
	if _, err := (Service{GOOS: "windows", Home: t.TempDir()}).Units(sp); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("windows: %v", err)
	}
}

func TestLaunchdLifecycle(t *testing.T) {
	home := t.TempDir()
	f := &fakeRun{loaded: map[string]bool{"dev.lazylongarm.longarm-daemon": true}, out: map[string]string{"launchctl print": "gui/501/dev.lazylongarm.longarm-daemon = {\n\tstate = running\n\tpid = 777\n}"}}
	s := Service{GOOS: "darwin", Home: home, UID: 501, Run: f.run}
	units, _ := s.Units(spec())
	if err := Write(units); err != nil {
		t.Fatal(err)
	}
	if !s.Installed() {
		t.Fatal("installed")
	}
	if err := s.Load(context.Background(), units); err != nil {
		t.Fatal(err)
	}
	st := s.Status(context.Background())
	if !st.Installed || !st.Loaded || !st.Running || st.PID != 777 || !st.Forwards || st.Manager != Launchd {
		t.Fatalf("status %+v", st)
	}
	if err := s.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	removed, err := s.Uninstall(context.Background())
	if err != nil || len(removed) != 2 || s.Installed() {
		t.Fatalf("uninstall %v %v", removed, err)
	}
	want := []string{
		// a loaded job is booted out and waited for before bootstrap
		"launchctl print gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl bootout gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl print gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl bootstrap gui/501 " + units[0].Path,
		"launchctl print gui/501/dev.lazylongarm.forward-up",
		"launchctl bootstrap gui/501 " + units[1].Path,
		"launchctl print gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl kickstart -k gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl print gui/501/dev.lazylongarm.forward-up",
		"launchctl bootout gui/501/dev.lazylongarm.forward-up",
		"launchctl print gui/501/dev.lazylongarm.forward-up",
		"launchctl print gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl bootout gui/501/dev.lazylongarm.longarm-daemon",
		"launchctl print gui/501/dev.lazylongarm.longarm-daemon",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
}

func TestSystemdStatusAndLinger(t *testing.T) {
	f := &fakeRun{out: map[string]string{
		"systemctl --user show": "LoadState=loaded\nActiveState=active\nMainPID=99\n",
		"loginctl show-user":    "Linger=no\n",
	}}
	s := Service{GOOS: "linux", Home: t.TempDir(), Run: f.run}
	st := s.Status(context.Background())
	if st.Installed || !st.Loaded || !st.Running || st.PID != 99 {
		t.Fatalf("%+v", st)
	}
	if l, ok := s.Linger(context.Background(), "u"); l || !ok {
		t.Fatal("linger no")
	}
	units, _ := s.Units(spec())
	f.calls = nil
	if err := s.Load(context.Background(), units); err != nil {
		t.Fatal(err)
	}
	want := "systemctl --user daemon-reload\n" +
		"systemctl --user enable lazylongarm-longarm-daemon.service\nsystemctl --user restart lazylongarm-longarm-daemon.service\n" +
		"systemctl --user enable lazylongarm-forward-up.service\nsystemctl --user restart --no-block lazylongarm-forward-up.service"
	if got := strings.Join(f.calls, "\n"); got != want {
		t.Fatalf("systemd load:\n%s", got)
	}
	f.fail = map[string]bool{"launchctl": true}
	if st := (Service{GOOS: "darwin", Home: t.TempDir(), Run: f.run}).Status(context.Background()); st.Loaded {
		t.Fatal("print failure = not loaded")
	}
}

func TestForeign(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := Service{GOOS: "darwin", Home: home}
	units, _ := s.Units(spec())
	_ = Write(units)
	hand := `<plist><dict><key>ProgramArguments</key><array>
		<string>/Users/u/.local/bin/longarm</string>
		<string>--config-dir</string>
		<string>/Users/u/.config/longarm</string>
		<string>daemon</string>
		<string>run</string>
	</array></dict></plist>`
	_ = os.WriteFile(filepath.Join(dir, "com.example.longarm.plist"), []byte(hand), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "com.example.other.plist"), []byte("<string>longarm</string><string>daemon</string><string>start</string>"), 0o644)
	got := s.Foreign()
	if len(got) != 1 || ForeignLabel(got[0]) != "com.example.longarm" {
		t.Fatalf("foreign %v", got)
	}
}

// launchd can refuse a bootstrap right after a bootout (EIO): Load retries.
func TestLaunchdBootstrapRetry(t *testing.T) {
	old := sleepCtx
	sleepCtx = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { sleepCtx = old })
	fails := 2
	var calls []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, args[0])
		if args[0] == "print" {
			return nil, errors.New("not loaded")
		}
		if args[0] == "bootstrap" && fails > 0 {
			fails--
			return nil, errors.New("Bootstrap failed: 5: Input/output error")
		}
		return nil, nil
	}
	s := Service{GOOS: "darwin", Home: t.TempDir(), UID: 501, Run: run}
	sp := spec()
	sp.Forwards = false
	units, _ := s.Units(sp)
	if err := s.Load(context.Background(), units); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "print,bootstrap,bootstrap,bootstrap" {
		t.Fatalf("calls %s", got)
	}
}
