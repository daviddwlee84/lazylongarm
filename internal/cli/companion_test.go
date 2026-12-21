package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
)

func runWith(t *testing.T, cfg string, tools companion.Tools, args ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(dir, "config.toml")
	if cfg != "" {
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LAZYLONGARM_CONFIG", path)
	var out, errb bytes.Buffer
	deps := Dependencies{Terminal: func(io.Reader, io.Writer) bool { return false }, Companion: tools}
	code := execute(context.Background(), args, strings.NewReader(""), &out, &errb, deps)
	return code, out.String(), errb.String()
}

const fleetCfg = `
[[targets]]
id = "worker-1"
name = "worker-1"
ssh_host = "worker-1"

[[targets]]
id = "worker-2"
name = "worker-2"
ssh_host = "me@worker-2.example.com"
dotfiles_bundle = "server"
`

func fakeTools(hc string) companion.Tools {
	return companion.Tools{
		LookPath: func(name string) (string, error) {
			if name == companion.HC {
				return "/bin/hc", nil
			}
			return "", errors.New("not found")
		},
		Run: func(context.Context, string, ...string) ([]byte, error) { return []byte(hc), nil },
	}
}

func TestCompanionStatusNoRemote(t *testing.T) {
	code, out, errOut := runWith(t, fleetCfg, fakeTools(`{"machines":[{"name":"worker-1","target":"worker-1","state":"connected"}]}`), "companion", "status", "--no-remote", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	var rep struct {
		Machines []companionRow `json:"machines"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Machines) != 2 || rep.Machines[0].Remotes["hc"] != "connected" || rep.Machines[1].Remotes["hc"] != "missing" || rep.Machines[0].Remotes["herdr"] != "not installed" || rep.Machines[0].Dotfiles != nil {
		t.Fatalf("%+v", rep.Machines)
	}
}

func TestCompanionRemotesDryRunAndTargets(t *testing.T) {
	tools := fakeTools(`{"machines":[{"name":"worker-1","target":"worker-1"}]}`)
	code, out, errOut := runWith(t, fleetCfg, tools, "companion", "remotes", "--all", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if !strings.Contains(out, `hc machine add me@worker-2.example.com --install --name worker-2`) || strings.Contains(out, "add worker-1 ") {
		t.Fatalf("plan: %s", out)
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "remotes"); code != 2 || !strings.Contains(errOut, "--all") {
		t.Fatalf("non-TTY without machines: %d %s", code, errOut)
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "remotes", "worker-1", "--all"); code != 2 || !strings.Contains(errOut, "not both") {
		t.Fatalf("args + --all: %d %s", code, errOut)
	}
	if code, out, _ := runWith(t, fleetCfg, tools, "companion", "remotes", "worker-1", "--yes"); code != 0 || !strings.Contains(out, "Nothing to register") {
		t.Fatalf("already registered: %d %q", code, out)
	}
}

func TestCompanionDotfilesNeedsRepoWhenNotInTerminal(t *testing.T) {
	code, _, errOut := runWith(t, fleetCfg, fakeTools(`{"machines":[]}`), "companion", "dotfiles")
	if code != 2 || !strings.Contains(errOut, "--all") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestCompanionStatusSurvivesAListError(t *testing.T) {
	tools := fakeTools("")
	tools.Run = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("socket path too long")
	}
	code, out, errOut := runWith(t, fleetCfg, tools, "companion", "status", "--no-remote", "--json")
	if code != 0 || !strings.Contains(out, `"hc": "error"`) || !strings.Contains(out, "socket path too long") {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "remotes", "--all", "--tool", "hc", "--dry-run"); code != 1 || !strings.Contains(errOut, "socket path too long") {
		t.Fatalf("remotes must fail on an unreadable list: %d %s", code, errOut)
	}
}

func sshClientFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := companion.WriteFileAtomic(filepath.Join(dir, "tls", "ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.toml"), []byte(`address="other.example.com:7443"`), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDashboardSSHAliasIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name, include       string
		chezmoi, fetchFails bool
	}{
		{"manual", "no", false, false},
		{"managed", "auto", true, false},
		{"host key failure", "no", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			clientDir := sshClientFixture(t)
			cfg := `default_hub = "first"
[[hubs]]
id = "first"
mode = "public"
address = "first.example.com:7443"
[[hubs]]
id = "other"
mode = "public"
address = "other.example.com:7443"
config_dir = "` + clientDir + `"
[companions.ssh]
file = "~/.ssh/aliases.conf"
include = "` + tc.include + `"
`
			path := filepath.Join(home, "config.toml")
			if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			tools := fakeTools("")
			if tc.chezmoi {
				tools.LookPath = func(string) (string, error) { return "chezmoi", nil }
			}
			fetchErr := errors.New("host key fetch failed")
			root, o := New(Dependencies{Companion: tools, Longarm: func(_ context.Context, dir string, args ...string) ([]byte, error) {
				if dir != clientDir || strings.Join(args, " ") != "ssh-config worker-1" {
					t.Errorf("unexpected client %q or args %v", dir, args)
				}
				if tc.fetchFails {
					return nil, fetchErr
				}
				return []byte(fmt.Sprintf("Host longarm-worker-1\n  ProxyCommand longarm --config-dir %s proxy worker-1\n  HostKeyAlias longarm-worker-1\n  StrictHostKeyChecking yes\n  UserKnownHostsFile %s/known_hosts\n", dir, dir)), nil
			}})
			var status string
			o.dashboardStatus = &status
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			root.SetArgs([]string{"--config", path, "companion", "ssh-config", "--hub", "other", "worker-1", "--yes"})
			err := root.ExecuteContext(context.Background())
			if err == nil {
				t.Fatal("unresolved alias reported as ready")
			}
			if _, e := os.Stat(companion.UserSSHConfig(home)); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("unexpected SSH config edit", e)
			}
			_, fileErr := os.Stat(filepath.Join(home, ".ssh", "aliases.conf"))
			if tc.fetchFails {
				if !errors.Is(err, fetchErr) || status != "" || !errors.Is(fileErr, os.ErrNotExist) {
					t.Fatalf("fetch failure: %v, status %q, file %v", err, status, fileErr)
				}
			} else if fileErr != nil || !strings.Contains(status, "Include ~/.ssh/aliases.conf") {
				t.Fatalf("manual setup: %v, status %q, file %v", err, status, fileErr)
			}
		})
	}
}

func TestCompanionSSHConfigAndLongarmRemotesDryRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	tools := companion.Tools{
		LookPath: func(name string) (string, error) {
			if name == "chezmoi" || name == companion.Herdr {
				return "", errors.New("not found")
			}
			return "/bin/" + name, nil
		},
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			switch name {
			case "ssh":
				return []byte("proxycommand none\n"), nil
			case companion.HC:
				return []byte(`{"machines":[{"name":"worker-1","target":"worker-1"}]}`), nil
			}
			return nil, errors.New("unexpected " + name)
		},
	}
	code, out, errOut := runWith(t, fleetCfg, tools, "companion", "ssh-config", "worker-1", "friend-box", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	for _, s := range []string{"longarm ssh-config worker-1 friend-box", filepath.Join(home, ".ssh", "lazylongarm", "longarm.conf"), "Include ~/.ssh/lazylongarm/*.conf"} {
		if !strings.Contains(out, s) {
			t.Errorf("plan lacks %q: %s", s, out)
		}
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "ssh-config", "worker-1", "--include", "maybe", "--dry-run"); code != 2 || !strings.Contains(errOut, "--include") {
		t.Fatalf("bad --include: %d %s", code, errOut)
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "ssh-config", "worker-1", "--remove"); code != 2 || !strings.Contains(errOut, "no workers") {
		t.Fatalf("--remove with workers: %d %s", code, errOut)
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "ssh-config", "--remove", "--yes"); code != 0 {
		t.Fatalf("--remove on a clean HOME: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "config")); !os.IsNotExist(err) {
		t.Fatalf("--remove created ~/.ssh/config: %v", err)
	}

	code, out, errOut = runWith(t, fleetCfg, tools, "companion", "remotes", "--all", "--transport", "longarm", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	for _, s := range []string{"ssh-aliases", "hc machine add longarm-worker-2 --install --name worker-2", "worker-1 (as worker-1)"} {
		if !strings.Contains(out, s) {
			t.Errorf("remotes plan lacks %q: %s", s, out)
		}
	}
	if code, _, errOut := runWith(t, fleetCfg, tools, "companion", "remotes", "--all", "--switch", "--dry-run"); code != 2 || !strings.Contains(errOut, "--transport longarm") {
		t.Fatalf("--switch without longarm: %d %s", code, errOut)
	}
}

func TestCompanionStatusShowsLongarmEntries(t *testing.T) {
	tools := fakeTools(`{"machines":[{"name":"worker-1","target":"worker-1","state":"connected"},{"name":"w1-la","target":"longarm-worker-1","state":"connected"},{"name":"w2","target":"longarm ssh worker-2 --","state":"connecting"}]}`)
	code, out, errOut := runWith(t, fleetCfg, tools, "companion", "status", "--no-remote", "--json")
	if code != 0 || !strings.Contains(out, `"hc": "connected +longarm"`) || !strings.Contains(out, `"hc": "connecting (longarm)"`) {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
}

func TestCompanionFerryUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"companion", "ferry", "pair", "worker-1", "worker-2:/in"}, "write <machine>:<path>"},
		{[]string{"companion", "ferry", "pair", "worker-1:/data", "worker-2:/in", "--via", "scp"}, "unknown relay adapter"},
		{[]string{"companion", "ferry", "pair", "worker-1:/data", "worker-2:/in", "--via", "rclone"}, "needs --remote"},
		{[]string{"companion", "ferry", "pair", "worker-1:/data", "worker-2:/in", "--via", "ghrelease"}, "needs --repo"},
		{[]string{"companion", "ferry", "pair", "worker-1:/data", "worker-2:/in", "--remote", "gdrive:"}, "--remote is for --via rclone"},
		{[]string{"companion", "ferry", "pair", "worker-1:/data", "worker-1:/in"}, "same machine"},
		{[]string{"companion", "ferry", "setup", "worker-1", "--backend", "dropbox"}, "unknown ferry backend"},
		{[]string{"companion", "ferry", "setup"}, "when not in a terminal"},
		{[]string{"companion", "ferry", "pair", "worker-1:/data", "worker-2:/in", "--ssh-host", "nas"}, "--ssh-host and --landing are for --via rsync"},
	} {
		code, _, errOut := runWith(t, fleetCfg, fakeTools(`{"machines":[]}`), tc.args...)
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: exit %d, stderr %q; want 2 and %q", tc.args, code, errOut, tc.want)
		}
	}
}

func TestSSHConfigCheckOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv("LAZYLONGARM_CONFIG", filepath.Join(home, "settings.toml"))
	if err := os.WriteFile(filepath.Join(home, "settings.toml"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	n := 0
	tools := companion.Tools{Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		n++
		if name != "ssh" || strings.Join(args, " ") != "-G -- longarm-build" {
			t.Fatal(name, args)
		}
		return []byte("hostname longarm-build\n"), nil
	}}
	code := execute(context.Background(), []string{"companion", "ssh-config", "build", "--check", "--json"}, strings.NewReader(""), &out, &diag, Dependencies{Companion: tools})
	if code != 1 || n != 1 || !strings.Contains(out.String(), `"status": "pending_manual"`) || !strings.Contains(diag.String(), "step-pending_manual") {
		t.Fatalf("%d %d %s %s", code, n, out.String(), diag.String())
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
}

func TestOrcaScopedDryRun(t *testing.T) {
	const cfg = `
[[hubs]]
id="dev"
mode="public"
address="dev.example.test:7443"
[[companions.orca]]
hub="dev"
worker="builder"
worker_id="stable"
session="orca-test"
runtime="bundle"
port=18080
name="Build"
`
	code, out, stderr := runWith(t, cfg, companion.Tools{}, "companion", "orca", "up", "--all", "--dry-run", "--json")
	if code != 0 || !json.Valid([]byte(out)) || !strings.Contains(out, "builder") {
		t.Fatalf("%d %q %s", code, out, stderr)
	}
}
