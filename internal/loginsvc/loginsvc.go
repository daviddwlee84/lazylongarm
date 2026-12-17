// Package loginsvc keeps the local Longarm client daemon (`longarm daemon
// run`) running as a per-user login service: a launchd LaunchAgent on macOS,
// a systemd user unit on Linux. A second, one-shot unit reopens the saved
// port-forward profiles (`lazylongarm forward up`) once the daemon is up.
//
// Upstream Longarm starts the daemon on demand (`longarm daemon start`) and
// nothing starts it again after a reboot; this package only writes unit
// files and drives launchctl / systemctl, it never talks to the daemon.
package loginsvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Manager names the service manager.
type Manager string

const (
	Launchd Manager = "launchd"
	Systemd Manager = "systemd"
)

// Runner runs a service-manager command and returns its combined output.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// ExecRunner runs commands with os/exec.
func ExecRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return out, fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return out, nil
}

// Spec is what the units run.
type Spec struct {
	Longarm     string // absolute path of the longarm binary
	Lazylongarm string // absolute path of the lazylongarm binary (forward up)
	ConfigDir   string // LONGARM_CONFIG_DIR; "" = Longarm's default
	LogFile     string // daemon log; "" = <config dir>/daemon.log
	AppConfig   string // lazylongarm config file passed as --config ("" = default)
	HubID       string // forward up --hub ("" = default hub)
	Forwards    bool   // also install the forward-up unit
}

// Unit is one file to write.
type Unit struct {
	Name    string // launchd label or systemd unit name
	Path    string
	Content string
}

// Service locates one daemon's units: Suffix separates the units of hubs
// that use their own LONGARM_CONFIG_DIR ("" for Longarm's default).
type Service struct {
	GOOS   string // "" = runtime.GOOS
	Home   string // "" = os.UserHomeDir
	UID    int    // launchd gui domain; 0 = os.Getuid
	Suffix string
	Run    Runner // nil = ExecRunner
}

// ErrUnsupported: no per-user service manager this package knows.
var ErrUnsupported = errors.New("login services are supported on macOS (launchd) and Linux (systemd --user) only")

func (s Service) goos() string {
	if s.GOOS != "" {
		return s.GOOS
	}
	return runtime.GOOS
}

func (s Service) home() (string, error) {
	if s.Home != "" {
		return s.Home, nil
	}
	return os.UserHomeDir()
}

func (s Service) uid() int {
	if s.UID != 0 {
		return s.UID
	}
	return os.Getuid()
}

func (s Service) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if s.Run != nil {
		return s.Run(ctx, name, args...)
	}
	return ExecRunner(ctx, name, args...)
}

// Manager returns the service manager of this OS.
func (s Service) Manager() (Manager, error) {
	switch s.goos() {
	case "darwin":
		return Launchd, nil
	case "linux":
		return Systemd, nil
	}
	return "", ErrUnsupported
}

var suffixRE = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

func (s Service) suffix(sep string) string {
	if s.Suffix == "" {
		return ""
	}
	return sep + suffixRE.ReplaceAllString(s.Suffix, "-")
}

// DaemonName is the daemon unit's label (launchd) or unit name (systemd).
func (s Service) DaemonName() string {
	if s.goos() == "darwin" {
		return "dev.lazylongarm.longarm-daemon" + s.suffix(".")
	}
	return "lazylongarm-longarm-daemon" + s.suffix("-") + ".service"
}

// ForwardsName is the forward-up unit's label or unit name.
func (s Service) ForwardsName() string {
	if s.goos() == "darwin" {
		return "dev.lazylongarm.forward-up" + s.suffix(".")
	}
	return "lazylongarm-forward-up" + s.suffix("-") + ".service"
}

func (s Service) dir() (string, error) {
	home, err := s.home()
	if err != nil {
		return "", err
	}
	if _, err := s.Manager(); err != nil {
		return "", err
	}
	if s.goos() == "darwin" {
		return filepath.Join(home, "Library", "LaunchAgents"), nil
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

func (s Service) path(name string) (string, error) {
	dir, err := s.dir()
	if err != nil {
		return "", err
	}
	if s.goos() == "darwin" {
		name += ".plist"
	}
	return filepath.Join(dir, name), nil
}

// DaemonPath is the daemon unit file.
func (s Service) DaemonPath() (string, error) { return s.path(s.DaemonName()) }

// ForwardsPath is the forward-up unit file.
func (s Service) ForwardsPath() (string, error) { return s.path(s.ForwardsName()) }

// Installed reports whether the daemon unit file exists.
func (s Service) Installed() bool {
	p, err := s.DaemonPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// Units renders the unit files for spec.
func (s Service) Units(spec Spec) ([]Unit, error) {
	if spec.Longarm == "" {
		return nil, errors.New("no longarm binary path")
	}
	if spec.Forwards && spec.Lazylongarm == "" {
		return nil, errors.New("no lazylongarm binary path")
	}
	logFile := spec.LogFile
	if logFile == "" {
		dir := spec.ConfigDir
		if dir == "" {
			home, err := s.home()
			if err != nil {
				return nil, err
			}
			dir = filepath.Join(home, ".config", "longarm")
		}
		logFile = filepath.Join(dir, "daemon.log")
	}
	daemonArgs := []string{spec.Longarm, "daemon", "run", "--log-file", logFile}
	fwdArgs := []string{spec.Lazylongarm}
	if spec.AppConfig != "" {
		fwdArgs = append(fwdArgs, "--config", spec.AppConfig)
	}
	fwdArgs = append(fwdArgs, "forward", "up", "--wait-daemon", "2m")
	if spec.HubID != "" {
		fwdArgs = append(fwdArgs, "--hub", spec.HubID)
	}
	env := map[string]string{"LONGARM_NO_UPDATE_NOTICE": "1", "PATH": servicePath(spec)}
	// A pinned forward-up resolves its own client through --hub. Exporting
	// that client's directory would also change every implicit config_dir.
	forwardEnv := env
	if spec.HubID != "" {
		forwardEnv = maps.Clone(env)
	}
	if spec.ConfigDir != "" {
		env["LONGARM_CONFIG_DIR"] = spec.ConfigDir
	}
	dp, err := s.DaemonPath()
	if err != nil {
		return nil, err
	}
	fp, err := s.ForwardsPath()
	if err != nil {
		return nil, err
	}
	var units []Unit
	if s.goos() == "darwin" {
		units = append(units, Unit{Name: s.DaemonName(), Path: dp, Content: plist(s.DaemonName(), daemonArgs, env, true, logFile+".launchd")})
		if spec.Forwards {
			units = append(units, Unit{Name: s.ForwardsName(), Path: fp, Content: plist(s.ForwardsName(), fwdArgs, forwardEnv, false, logFile+".forward-up")})
		}
		return units, nil
	}
	units = append(units, Unit{Name: s.DaemonName(), Path: dp, Content: systemdUnit(
		"Longarm client daemon (port forwards, hub events)", daemonArgs, env,
		"Type=simple\nRestart=always\nRestartSec=10", "")})
	if spec.Forwards {
		units = append(units, Unit{Name: s.ForwardsName(), Path: fp, Content: systemdUnit(
			"Reopen saved Longarm port forwards", fwdArgs, forwardEnv,
			"Type=oneshot\nRemainAfterExit=yes", "After="+s.DaemonName()+"\nWants="+s.DaemonName())})
	}
	return units, nil
}

// servicePath is a minimal PATH for a login service (launchd starts jobs with
// /usr/bin:/bin:/usr/sbin:/sbin only): the binaries' own directories first.
func servicePath(spec Spec) string {
	var dirs []string
	seen := map[string]bool{}
	for _, d := range []string{filepath.Dir(spec.Longarm), filepath.Dir(spec.Lazylongarm), "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		if d == "." || d == "" || seen[d] {
			continue
		}
		seen[d] = true
		dirs = append(dirs, d)
	}
	return strings.Join(dirs, ":")
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func plist(label string, args []string, env map[string]string, keepAlive bool, stderrBase string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + xmlEscape(label) + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range args {
		b.WriteString("\t\t<string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	for _, k := range sortedKeys(env) {
		b.WriteString("\t\t<key>" + xmlEscape(k) + "</key>\n\t\t<string>" + xmlEscape(env[k]) + "</string>\n")
	}
	b.WriteString("\t</dict>\n\t<key>RunAtLoad</key>\n\t<true/>\n")
	if keepAlive {
		b.WriteString("\t<key>KeepAlive</key>\n\t<true/>\n\t<key>ThrottleInterval</key>\n\t<integer>10</integer>\n\t<key>ProcessType</key>\n\t<string>Interactive</string>\n")
	}
	b.WriteString("\t<key>StandardOutPath</key>\n\t<string>" + xmlEscape(stderrBase+".out") + "</string>\n")
	b.WriteString("\t<key>StandardErrorPath</key>\n\t<string>" + xmlEscape(stderrBase+".err") + "</string>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`)
	return `"` + r.Replace(s) + `"`
}

func systemdUnit(desc string, args []string, env map[string]string, service, unitExtra string) string {
	var b strings.Builder
	b.WriteString("# Written by lazylongarm (lazylongarm daemon install); `lazylongarm daemon uninstall` removes it.\n")
	b.WriteString("[Unit]\nDescription=" + desc + "\n")
	if unitExtra != "" {
		b.WriteString(unitExtra + "\n")
	}
	b.WriteString("\n[Service]\n" + service + "\n")
	for _, k := range sortedKeys(env) {
		b.WriteString("Environment=" + systemdQuote(k+"="+env[k]) + "\n")
	}
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = systemdQuote(a)
	}
	b.WriteString("ExecStart=" + strings.Join(q, " ") + "\n")
	b.WriteString("\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Write writes units (0644, creating the directory).
func Write(units []Unit) error {
	for _, u := range units {
		if err := os.MkdirAll(filepath.Dir(u.Path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(u.Path, []byte(u.Content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s Service) domain() string { return "gui/" + strconv.Itoa(s.uid()) }

// Load (re)loads written units and starts them: launchctl bootout + bootstrap,
// or systemctl --user daemon-reload + enable --now (restart when running).
func (s Service) Load(ctx context.Context, units []Unit) error {
	m, err := s.Manager()
	if err != nil {
		return err
	}
	if m == Launchd {
		for _, u := range units {
			if err := s.bootout(ctx, u.Name); err != nil {
				return err
			}
			// bootstrap right after a bootout can still fail with
			// "Bootstrap failed: 5: Input/output error": retry briefly.
			var err error
			for i := 0; i < 5; i++ {
				if _, err = s.run(ctx, "launchctl", "bootstrap", s.domain(), u.Path); err == nil {
					break
				}
				if serr := sleepCtx(ctx, time.Second); serr != nil {
					return serr
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := s.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	for _, u := range units {
		if _, err := s.run(ctx, "systemctl", "--user", "enable", u.Name); err != nil {
			return err
		}
		// The forward-up oneshot is started without waiting, as launchd
		// does: a forward that cannot open now must not fail the install
		// (its result is in `journalctl --user -u <unit>`).
		args := []string{"--user", "restart", u.Name}
		if u.Name != s.DaemonName() {
			args = []string{"--user", "restart", "--no-block", u.Name}
		}
		if _, err := s.run(ctx, "systemctl", args...); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall stops and removes both units (missing ones are fine).
func (s Service) Uninstall(ctx context.Context) ([]string, error) {
	m, err := s.Manager()
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, name := range []string{s.ForwardsName(), s.DaemonName()} {
		p, err := s.path(name)
		if err != nil {
			return removed, err
		}
		if m == Launchd {
			if err := s.bootout(ctx, name); err != nil {
				return removed, err
			}
		} else {
			_, _ = s.run(ctx, "systemctl", "--user", "disable", "--now", name)
		}
		if err := os.Remove(p); err == nil {
			removed = append(removed, p)
		} else if !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
	}
	if m == Systemd {
		_, _ = s.run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return removed, nil
}

// Restart restarts the daemon through the service manager, so it comes back
// with the identity (certificate) its config directory now holds.
func (s Service) Restart(ctx context.Context) error {
	m, err := s.Manager()
	if err != nil {
		return err
	}
	if m == Launchd {
		_, err = s.run(ctx, "launchctl", "kickstart", "-k", s.domain()+"/"+s.DaemonName())
		return err
	}
	_, err = s.run(ctx, "systemctl", "--user", "restart", s.DaemonName())
	return err
}

// State is the daemon unit as the service manager sees it.
type State struct {
	Manager   Manager `json:"manager"`
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	Installed bool    `json:"installed"`
	Loaded    bool    `json:"loaded"`
	Running   bool    `json:"running"`
	PID       int     `json:"pid,omitempty"`
	Forwards  bool    `json:"forwards"` // the forward-up unit is installed
	Error     string  `json:"error,omitempty"`
}

var (
	launchdPID   = regexp.MustCompile(`(?m)^\s*pid = (\d+)`)
	launchdState = regexp.MustCompile(`(?m)^\s*state = (\S+)`)
)

// Status reads the daemon unit's state; it never fails, errors land in State.
func (s Service) Status(ctx context.Context) State {
	st := State{Name: s.DaemonName()}
	m, err := s.Manager()
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Manager = m
	st.Path, _ = s.DaemonPath()
	st.Installed = s.Installed()
	if fp, err := s.ForwardsPath(); err == nil {
		if _, err := os.Stat(fp); err == nil {
			st.Forwards = true
		}
	}
	if m == Launchd {
		out, err := s.run(ctx, "launchctl", "print", s.domain()+"/"+s.DaemonName())
		if err != nil {
			return st // not loaded
		}
		st.Loaded = true
		if mm := launchdState.FindSubmatch(out); mm != nil {
			st.Running = string(mm[1]) == "running"
		}
		if mm := launchdPID.FindSubmatch(out); mm != nil {
			st.PID, _ = strconv.Atoi(string(mm[1]))
		}
		return st
	}
	out, err := s.run(ctx, "systemctl", "--user", "show", s.DaemonName(), "--property=LoadState,ActiveState,MainPID")
	if err != nil {
		st.Error = firstLine(err.Error())
		return st
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	st.Loaded = props["LoadState"] == "loaded"
	st.Running = props["ActiveState"] == "active"
	st.PID, _ = strconv.Atoi(props["MainPID"])
	return st
}

// Linger reports whether systemd keeps this user's services running without
// a login session (`loginctl enable-linger`); ok is false when unknown.
func (s Service) Linger(ctx context.Context, user string) (linger, ok bool) {
	if s.goos() != "linux" {
		return true, true
	}
	out, err := s.run(ctx, "loginctl", "show-user", user, "--property=Linger")
	if err != nil {
		return false, false
	}
	return strings.TrimSpace(string(out)) == "Linger=yes", true
}

// Foreign lists other per-user units that run `longarm daemon run` (a
// hand-written LaunchAgent, say): two supervisors would fight over the daemon.
func (s Service) Foreign() []string {
	dir, err := s.dir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	own := map[string]bool{}
	for _, n := range []string{s.DaemonName(), s.ForwardsName()} {
		if p, err := s.path(n); err == nil {
			own[filepath.Base(p)] = true
		}
	}
	var out []string
	for _, e := range entries {
		ext := map[bool]string{true: ".plist", false: ".service"}[s.goos() == "darwin"]
		if e.IsDir() || !strings.HasSuffix(e.Name(), ext) || own[e.Name()] || strings.HasPrefix(e.Name(), "dev.lazylongarm.") || strings.HasPrefix(e.Name(), "lazylongarm-") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil || len(b) > 1<<20 {
			continue
		}
		if runsDaemon(string(b)) {
			out = append(out, p)
		}
	}
	return out
}

var (
	plistDaemonRun   = regexp.MustCompile(`longarm</string>\s*(?:<string>[^<]*</string>\s*)*?<string>daemon</string>\s*<string>run</string>`)
	systemdDaemonRun = regexp.MustCompile(`(?m)^ExecStart=\S*longarm\b.*\bdaemon run\b`)
)

func runsDaemon(content string) bool {
	return plistDaemonRun.MatchString(content) || systemdDaemonRun.MatchString(content)
}

// ForeignLabel is the launchd label of a foreign plist (its file name).
func ForeignLabel(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".plist")
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// RetireForeign stops a foreign unit (Foreign) and renames its file to
// <file>.disabled-by-lazylongarm so it does not come back at the next login;
// renaming it back restores it. It returns the new path.
func (s Service) RetireForeign(ctx context.Context, path string) (string, error) {
	m, err := s.Manager()
	if err != nil {
		return "", err
	}
	if m == Launchd {
		if err := s.bootout(ctx, ForeignLabel(path)); err != nil {
			return "", err
		}
	} else {
		_, _ = s.run(ctx, "systemctl", "--user", "disable", "--now", filepath.Base(path))
	}
	dst := path + ".disabled-by-lazylongarm"
	if err := os.Rename(path, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// Same reports whether every unit file already has exactly this content.
func Same(units []Unit) bool {
	for _, u := range units {
		b, err := os.ReadFile(u.Path)
		if err != nil || string(b) != u.Content {
			return false
		}
	}
	return true
}

// sleepCtx waits d (tests shorten it).
var sleepCtx = func(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// bootout unloads a launchd job and waits until launchd has let go of it
// (bootout returns before the job is gone).
func (s Service) bootout(ctx context.Context, label string) error {
	target := s.domain() + "/" + label
	if _, err := s.run(ctx, "launchctl", "print", target); err != nil {
		return nil // not loaded
	}
	_, _ = s.run(ctx, "launchctl", "bootout", target)
	for i := 0; i < 50; i++ {
		if _, err := s.run(ctx, "launchctl", "print", target); err != nil {
			return nil
		}
		if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
	return fmt.Errorf("launchctl bootout %s: the job is still loaded after 5s", target)
}

// RemoveForwards stops and removes the forward-up unit only (install
// --no-forwards over an earlier install). It reports whether one existed.
func (s Service) RemoveForwards(ctx context.Context) (bool, error) {
	m, err := s.Manager()
	if err != nil {
		return false, err
	}
	p, err := s.ForwardsPath()
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(p); err != nil {
		return false, nil
	}
	if m == Launchd {
		if err := s.bootout(ctx, s.ForwardsName()); err != nil {
			return false, err
		}
	} else {
		_, _ = s.run(ctx, "systemctl", "--user", "disable", "--now", s.ForwardsName())
	}
	if err := os.Remove(p); err != nil {
		return false, err
	}
	if m == Systemd {
		_, _ = s.run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return true, nil
}
