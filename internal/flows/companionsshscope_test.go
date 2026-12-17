package flows

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
)

// All SSH parsing is local (-G) and isolated from both user and system
// configuration (-F). No real longarm binary or host keys are required.
func TestScopedAliasesOpenSSH(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH not installed")
	}
	ctx := context.Background()
	req := sshReq(t, "build")
	req.Home = "" // Force absolute Include paths; ssh expands ~ via passwd.
	req.Include = IncludeAuto
	line := companion.IncludeLine(req.File, req.Home) + "\n"
	write := func(path, text string) {
		t.Helper()
		if err := companion.WriteFileAtomic(path, []byte(text), 0600, 0700); err != nil {
			t.Fatal(err)
		}
	}
	tools := companion.Tools{Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "ssh" || args[0] != "-G" {
			t.Fatalf("unexpected call %s %v", name, args)
		}
		return exec.CommandContext(ctx, ssh, "-F", req.UserConfig, "-G", "--", args[len(args)-1]).Output()
	}}
	calls := 0
	generate := func(dir string) string {
		return fmt.Sprintf("Host longarm-build\n  HostName build\n  User longarm\n  ProxyCommand /opt/bin/longarm --config-dir %s proxy build\n  HostKeyAlias longarm-build\n  UserKnownHostsFile %s/known_hosts\n  StrictHostKeyChecking yes\n", dir, dir)
	}
	deps := SSHConfigDeps{Tools: tools, Longarm: func(ctx context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "ssh-config build" {
			t.Fatal(args)
		}
		calls++
		return []byte(generate(req.ConfigDir)), nil
	}}
	run := func(want plan.Status) {
		t.Helper()
		state, err := ReadSSHConfigState(ctx, req, tools)
		if err != nil {
			t.Fatal(err)
		}
		p, err := BuildCompanionSSHConfig(req, state, deps)
		if err != nil {
			t.Fatal(err)
		}
		results, err := (&plan.Runner{}).Run(ctx, p, plan.NewEnv(), p.Digest())
		if want == "" {
			if err != nil || len(results) != 0 {
				t.Fatalf("expected no changes, got %+v, %v", results, err)
			}
			return
		}
		if len(results) == 0 || results[len(results)-1].Status != want {
			t.Fatalf("%v: %+v", err, results)
		}
		if want == plan.PendingManual {
			hint := results[len(results)-1].Fix
			if !errors.Is(err, plan.ErrPendingManual) || !strings.Contains(hint, ":3 is inside") || !strings.Contains(hint, "--check --hub team build") {
				t.Fatal(err, hint)
			}
		}
	}
	original := generate(filepath.Join(filepath.Dir(req.File), "primary"))
	write(req.File, original)
	req.HubID = "team"
	req.ConfigDir = filepath.Join(filepath.Dir(req.File), req.HubID)
	for _, block := range []string{"Host unrelated", "Match host unrelated"} {
		misplaced := block + "\n\n" + line
		write(req.UserConfig, misplaced)
		run(plan.PendingManual)
		req.CheckOnly = true
		run(plan.PendingManual)
		req.CheckOnly = false
		got, _ := os.ReadFile(req.UserConfig)
		if string(got) != misplaced {
			t.Fatalf("overwrote user rule %s", got)
		}
	}
	if calls != 1 {
		t.Fatalf("repeated key fetch: %d", calls)
	}
	write(req.UserConfig, line+"Host unrelated\n")
	req.CheckOnly = true
	run("")
	req.CheckOnly = false
	req.HubID = "home"
	req.ConfigDir = filepath.Join(filepath.Dir(req.File), req.HubID)
	run(plan.Verified)
	run("")
	for _, hub := range []string{"team", "home"} {
		dir := filepath.Join(filepath.Dir(req.File), hub)
		if ok, err := tools.AliasResolves(ctx, hub, "build", dir); err != nil || !ok {
			t.Fatal(hub, err)
		}
		if _, err := tools.AliasResolves(ctx, hub, "build", dir+"-wrong"); err == nil {
			t.Fatal("different hub's client accepted")
		}
	}
	old, _ := os.ReadFile(req.File)
	if !strings.Contains(string(old), original) || calls != 2 {
		t.Fatalf("legacy alias changed or refetched: %s; calls: %d", old, calls)
	}
	if ok, err := tools.AliasResolves(ctx, "", "build", ""); err != nil || !ok {
		t.Fatal(err)
	}
}

func TestPendingManualBlocksRemotes(t *testing.T) {
	req := sshReq(t, "build")
	req.Include = IncludeNo
	tools := fakeSSH(t, req, false)
	var calls []string
	p, err := BuildCompanionRemotes(RemotesRequest{Transport: TransportLongarm, SSH: req, Tools: []string{companion.HC}, Targets: []RemoteTarget{{Name: "build", Worker: "build"}}}, RemotesDeps{Tools: tools, Lists: map[string][]companion.Remote{companion.HC: nil}, SSH: SSHConfigDeps{Tools: tools, Longarm: fakeLongarm(&calls)}})
	if err != nil {
		t.Fatal(err)
	}
	results, err := (&plan.Runner{}).Run(context.Background(), p, plan.NewEnv(), p.Digest())
	if !errors.Is(err, plan.ErrPendingManual) || len(results) != 3 || results[2].Status != plan.Stopped {
		t.Fatalf("%v: %+v", err, results)
	}
}

func TestSSHCreateOnlyAndUnknownSource(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		unknown bool
		status  plan.Status
	}{
		{IncludeAuto, false, plan.PendingManual}, {IncludeNo, false, plan.PendingManual}, {IncludeYes, false, plan.Verified}, {IncludeAuto, true, plan.PendingManual},
	} {
		t.Run(fmt.Sprintf("%s/unknown=%v", tc.mode, tc.unknown), func(t *testing.T) {
			req := sshReq(t, "build")
			req.Include = tc.mode
			original := "Host unrelated\n  User guest\n"
			if err := companion.WriteFileAtomic(req.UserConfig, []byte(original), 0600, 0700); err != nil {
				t.Fatal(err)
			}
			tools := fakeSSH(t, req, true)
			run := tools.Run
			tools.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "chezmoi" {
					if tc.unknown {
						return nil, errors.New("unable to inspect source")
					}
					return []byte("/src/private_dot_ssh/create_private_config\n"), nil
				}
				return run(ctx, name, args...)
			}
			ctx := context.Background()
			st, err := ReadSSHConfigState(ctx, req, tools)
			if err != nil || st.CreateOnly == tc.unknown || st.UnknownSource != tc.unknown {
				t.Fatalf("%v: %+v", err, st)
			}
			var calls []string
			p, err := BuildCompanionSSHConfig(req, st, SSHConfigDeps{Tools: tools, Longarm: fakeLongarm(&calls)})
			if err != nil {
				t.Fatal(err)
			}
			results, err := (&plan.Runner{}).Run(ctx, p, plan.NewEnv(), p.Digest())
			if len(results) == 0 || results[len(results)-1].Status != tc.status {
				t.Fatalf("%v: %+v", err, results)
			}
			config, _ := os.ReadFile(req.UserConfig)
			backup, _ := os.ReadFile(backupPath(req.UserConfig))
			if tc.mode == IncludeYes {
				if string(backup) != original || !strings.HasPrefix(string(config), companion.IncludeBegin) {
					t.Fatal("expected backup and root Include")
				}
			} else if string(config) != original || backup != nil {
				t.Fatal("edited root without consent")
			}
		})
	}
}
