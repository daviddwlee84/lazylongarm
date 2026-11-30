package flows

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/connection"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
)

func TestCompanionFerrySetupPlansInstallAndLogin(t *testing.T) {
	f := ubuntu()
	f.Host, f.Has["curl"] = "worker-1", true
	p, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "worker-1", Name: "worker-1", Login: true, Interactive: true}, f, companion.FerryState{}, FerryDeps{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(p); got != "install-ferry,install-baidupcs,login-baidupcs,verify,save-target" {
		t.Fatalf("steps %s", got)
	}
	js, _ := json.Marshal(p.JSON())
	for _, s := range []string{"install uv into ~/.local/bin", "uv tool install '" + companion.DefaultFerrySpec + "'", "releases/download/" + companion.BaiduPCSVersion + "/BaiduPCS-Go-" + companion.BaiduPCSVersion + "-linux-amd64.zip", "BaiduPCS-Go login", "publishes no checksums"} {
		if !strings.Contains(string(js), s) {
			t.Errorf("plan lacks %q: %s", s, js)
		}
	}
}

func TestCompanionFerrySetupSkipsInstalledAndRecords(t *testing.T) {
	f := ubuntu()
	f.Host = "worker-1"
	cfg := dotfilesCfg(t) // has target worker-1
	state := companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", UV: "/x/uv", BaiduPCS: "/x/BaiduPCS-Go"}
	deps := FerryDeps{Config: cfg, State: func(context.Context, *plan.Env, string) (companion.FerryState, error) { return state, nil }}
	p, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "worker-1", Login: true, Interactive: true}, f, state, deps)
	if err != nil {
		t.Fatal(err)
	}
	env := plan.NewEnv()
	var login string
	env.Interactive = func(_ context.Context, r connection.Request) error {
		login = r.Script
		state.BaiduPCSLogin = true
		return nil
	}
	results, err := (&plan.Runner{}).Run(context.Background(), p, env, p.Digest())
	if err != nil {
		t.Fatal(err)
	}
	if ids(p) != "install-ferry,login-baidupcs,verify,save-target" || results[0].Status != plan.Skipped || results[1].Status != plan.Done {
		t.Fatalf("results %+v", results)
	}
	if !strings.HasSuffix(login, `exec "$bp" login`) {
		t.Fatalf("login script %q", login)
	}
	tg, _ := cfg.TargetByHost("worker-1")
	if tg.FerryVersion != "0.2.0" || strings.Join(tg.FerryBackends, ",") != "baidupcs" || tg.FerryCheckedAt == "" {
		t.Fatalf("target %+v", tg)
	}
}

func TestCompanionFerrySetupRefusalsAndWarnings(t *testing.T) {
	f := ubuntu()
	if _, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "h", Login: true}, f, companion.FerryState{UV: "/x"}, FerryDeps{}); err == nil || !strings.Contains(err.Error(), "need a terminal") {
		t.Fatalf("login without terminal: %v", err)
	}
	f.OS = "windows"
	if _, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "h"}, f, companion.FerryState{UV: "/x"}, FerryDeps{}); err == nil {
		t.Fatal("windows accepted")
	}
	f = ubuntu()
	if _, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "h", Backends: []string{"dropbox"}}, f, companion.FerryState{UV: "/x"}, FerryDeps{}); err == nil {
		t.Fatal("unknown backend accepted")
	}
	p, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "h", Backends: []string{companion.BackendRclone, companion.BackendGH}}, f,
		companion.FerryState{Ferry: "/x/ferry", UV: "/x/uv", GH: "/x/gh"}, FerryDeps{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(p); got != "install-ferry,verify,save-target" {
		t.Fatalf("steps %s", got)
	}
	w := strings.Join(p.Warnings, "\n")
	for _, s := range []string{"rclone is not installed on", "gh is not signed in on", "sign in there with gh auth login"} {
		if !strings.Contains(w, s) {
			t.Errorf("warnings lack %q:\n%s", s, w)
		}
	}
}

func ferryPairReq() FerryPairRequest {
	return FerryPairRequest{
		Job:      companion.FerryJob{Name: "run42", Root: "/data/run42", Glob: "*", Dest: "/srv/in", Adapter: "baidupcs", Prefix: "/ferry/run42"},
		Sender:   FerryEnd{Host: "worker-1", Name: "worker-1", Record: "worker-1", OS: "linux", JobPath: "/home/u/.config/ferry/jobs/run42.toml"},
		Receiver: FerryEnd{Host: "worker-2", Name: "worker-2", Record: "worker-2", OS: "darwin", JobPath: "/Users/u/.config/ferry/jobs/run42.toml"},
	}
}

func TestCompanionFerryPairPlan(t *testing.T) {
	ready := companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", BaiduPCS: "/x/b", BaiduPCSLogin: true}
	req := ferryPairReq()
	req.Service = true
	p, err := BuildCompanionFerryPair(req, ready, ready, FerryDeps{})
	if err != nil {
		t.Fatal(err)
	}
	// worker-2 is macOS: only the sender gets a service.
	if got := ids(p); got != "job-worker-1,job-worker-2,doctor-sender,doctor-receiver,plan,service-sender,save-job" {
		t.Fatalf("steps %s", got)
	}
	var b strings.Builder
	p.Render(&b)
	for _, s := range []string{"worker-1:/data/run42 (*)", `dest = "/srv/in"`, "sender worker-1, receiver worker-2", "kept (delete_source = never)", "worker-2 is not Linux", "not the Longarm hub"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("review lacks %q:\n%s", s, b.String())
		}
	}
	req = ferryPairReq()
	req.Job.DeleteSource = "after_receiver_ack"
	p, _ = BuildCompanionFerryPair(req, ready, ready, FerryDeps{})
	b.Reset()
	p.Render(&b)
	if !strings.Contains(b.String(), "DELETED on the sender") {
		t.Errorf("deletion not called out:\n%s", b.String())
	}
}

func TestCompanionFerryPairRefusals(t *testing.T) {
	ready := companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", BaiduPCS: "/x/b", BaiduPCSLogin: true}
	req := ferryPairReq()
	if _, err := BuildCompanionFerryPair(req, ready, companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", BaiduPCS: "/x/b"}, FerryDeps{}); err == nil || !strings.Contains(err.Error(), "baidupcs is not signed in on worker-2 (run: lazylongarm companion ferry setup worker-2 --backend baidupcs)") {
		t.Fatalf("unsigned receiver: %v", err)
	}
	if _, err := BuildCompanionFerryPair(req, companion.FerryState{}, ready, FerryDeps{}); err == nil || !strings.Contains(err.Error(), "ferry is not installed on worker-1") {
		t.Fatalf("no ferry: %v", err)
	}
	req.Job.Adapter, req.Job.Options = "rclone", map[string]string{"remote": "gdrive:"}
	rc := companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", Rclone: "/x/rclone", RcloneRemotes: []string{"s3:"}}
	if _, err := BuildCompanionFerryPair(req, rc, rc, FerryDeps{}); err == nil || !strings.Contains(err.Error(), `has no remote "gdrive:"`) {
		t.Fatalf("missing rclone remote: %v", err)
	}
	req = ferryPairReq()
	req.Receiver.Host = req.Sender.Host
	if _, err := BuildCompanionFerryPair(req, ready, ready, FerryDeps{}); err == nil {
		t.Fatal("same machine accepted")
	}
}

func TestReadCompanionStateLocally(t *testing.T) {
	s, err := ReadCompanionState(context.Background(), plan.NewEnv(), "")
	if err != nil || s.DotfilesErr != nil || s.FerryErr != nil {
		t.Fatalf("%v %v %v", err, s.DotfilesErr, s.FerryErr)
	}
}

func TestCompanionFerryPairVersions(t *testing.T) {
	ready := companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", BaiduPCS: "/x/b", BaiduPCSLogin: true}
	old := ready
	old.Version = "0.1.0"
	if _, err := BuildCompanionFerryPair(ferryPairReq(), ready, old, FerryDeps{}); err == nil || !strings.Contains(err.Error(), "ferry 0.1.0 on worker-2 is older than 0.2.0; run: lazylongarm companion ferry setup worker-2 --upgrade") {
		t.Fatalf("old receiver: %v", err)
	}
	newer := ready
	newer.Version = "0.3.0"
	if _, err := BuildCompanionFerryPair(ferryPairReq(), newer, ready, FerryDeps{}); err == nil || !strings.Contains(err.Error(), "ferry versions differ (worker-1 0.3.0, worker-2 0.2.0)") || !strings.Contains(err.Error(), "setup worker-1 worker-2 --upgrade") {
		t.Fatalf("mismatch: %v", err)
	}
}

func TestCompanionFerryPairRsync(t *testing.T) {
	st := companion.FerryState{Ferry: "/x/ferry", Version: "0.2.0", Rsync: "/usr/bin/rsync"}
	req := ferryPairReq()
	landing := "/Users/u/.cache/ferry/run42/landing"
	req.Job.Adapter, req.Job.Options = "rsync", map[string]string{"host": "longarm-worker-2", "root": landing}
	req.Job.ReceiverAdapter, req.Job.ReceiverOptions = "local", map[string]string{"root": landing}
	req.RsyncHost = "longarm-worker-2"
	req.RsyncRoute = companion.SSHRoute{HostName: "worker-2", ProxyCommand: "longarm proxy worker-2"}
	p, err := BuildCompanionFerryPair(req, st, st, FerryDeps{})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	p.Render(&b)
	for _, s := range []string{"rsync over ssh from worker-1 to longarm-worker-2 (worker-2), landing in " + landing, "takes the hub's relay", "[remote.sides.receiver]", "non-interactive ssh"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("review lacks %q:\n%s", s, b.String())
		}
	}
	if strings.Contains(b.String(), "not the Longarm hub") {
		t.Error("rsync job claims to avoid the hub")
	}
	noRsync := st
	noRsync.Rsync = ""
	if _, err := BuildCompanionFerryPair(req, st, noRsync, FerryDeps{}); err == nil || !strings.Contains(err.Error(), "rsync is not installed on worker-2") {
		t.Fatalf("no rsync: %v", err)
	}
}

func TestCompanionFerrySetupUpgradesOutdated(t *testing.T) {
	f := ubuntu()
	state := companion.FerryState{Ferry: "/x/ferry", Version: "0.1.0", UV: "/x/uv", BaiduPCS: "/x/b", BaiduPCSLogin: true}
	p, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "h"}, f, state, FerryDeps{State: func(context.Context, *plan.Env, string) (companion.FerryState, error) { return state, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Title != "Upgrade ferry (0.1.0 is older than 0.2.0)" || !strings.Contains(p.Steps[0].Actions[0].Display, "--reinstall") {
		t.Fatalf("%+v", p.Steps[0])
	}
	if skip, _ := p.Steps[0].Check(context.Background(), plan.NewEnv()); skip {
		t.Fatal("outdated ferry skipped")
	}
}

// fakeInstalls answers install commands: the remote install fails with
// remoteErr, the local wheel build "builds" a file, and remote installs
// from stdin are recorded.
type fakeInstalls struct {
	t         *testing.T
	remoteErr error
	pushed    map[string][]byte // script name -> stdin
	calls     []string
}

func (f *fakeInstalls) run(_ context.Context, _ *plan.Env, r connection.Request) (connection.Result, error) {
	switch {
	case r.Script == companion.FerryInstallScript:
		f.calls = append(f.calls, "remote-ferry")
		return connection.Result{}, f.remoteErr
	case r.Script == companion.BaiduPCSInstallScript && len(r.Stdin) == 0:
		f.calls = append(f.calls, "remote-baidupcs")
		return connection.Result{}, f.remoteErr
	case r.Script == companion.FerryWheelBuildScript:
		f.calls = append(f.calls, "build-"+r.Args[0])
		if r.Host != "" {
			f.t.Fatalf("wheel built on %s", r.Host)
		}
		p := r.Args[3] + "/dist/ferry-0.2.0-py3-none-any.whl"
		if err := os.MkdirAll(r.Args[3]+"/dist", 0o755); err != nil {
			return connection.Result{}, err
		}
		if err := os.WriteFile(p, []byte("wheel"), 0o644); err != nil {
			return connection.Result{}, err
		}
		return connection.Result{Stdout: []byte("wheel=" + p + "\n")}, nil
	case r.Script == companion.FerryWheelInstallScript:
		f.calls = append(f.calls, "push-ferry:"+r.Host+":"+r.Args[0])
		f.pushed["ferry"] = r.Stdin
	case r.Script == companion.BaiduPCSInstallScript:
		f.calls = append(f.calls, "push-baidupcs:"+r.Host+":"+r.Args[0])
		f.pushed["baidupcs"] = r.Stdin
	default:
		f.t.Fatalf("unexpected command %q", r.Script)
	}
	return connection.Result{}, nil
}

func runFerrySetup(t *testing.T, req FerrySetupRequest, current companion.FerryState, fi *fakeInstalls) error {
	t.Helper()
	f := ubuntu()
	f.Host, f.Has["curl"] = req.Host, true
	deps := FerryDeps{
		State: func(context.Context, *plan.Env, string) (companion.FerryState, error) { return current, nil },
		Run:   fi.run,
		Fetch: func(_ context.Context, url string) ([]byte, error) {
			fi.calls = append(fi.calls, "fetch")
			return []byte("zip:" + url), nil
		},
	}
	p, err := BuildCompanionFerrySetup(req, f, current, deps)
	if err != nil {
		t.Fatal(err)
	}
	// Run just the install steps: the fake state never changes, so verify
	// and the checks are not what these tests look at.
	env := plan.NewEnv()
	for _, s := range p.Steps {
		if strings.HasPrefix(s.ID, "install-") {
			if err := s.Apply(context.Background(), env); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestCompanionFerrySetupCopiesFromHereWhenTheRemoteInstallFails(t *testing.T) {
	old := companion.FerryState{Ferry: "/x/ferry", Version: "0.1.0", UV: "/x/uv"}
	fi := &fakeInstalls{t: t, remoteErr: &connection.CommandError{ExitCode: 2, Stderr: "fatal: unable to access 'https://github.com/...': Empty reply from server"}, pushed: map[string][]byte{}}
	if err := runFerrySetup(t, FerrySetupRequest{Host: "worker-1"}, old, fi); err != nil {
		t.Fatal(err)
	}
	want := "remote-ferry,build-git,push-ferry:worker-1:ferry-0.2.0-py3-none-any.whl,remote-baidupcs,fetch,push-baidupcs:worker-1:-"
	if got := strings.Join(fi.calls, ","); got != want {
		t.Fatalf("calls %s\nwant  %s", got, want)
	}
	if string(fi.pushed["ferry"]) != "wheel" || !strings.HasPrefix(string(fi.pushed["baidupcs"]), "zip:https://github.com/qjfoidnh/BaiduPCS-Go/releases/download/") {
		t.Fatalf("pushed %q", fi.pushed)
	}

	// An SSH failure (exit 255) is not worth copying over the same SSH.
	fi = &fakeInstalls{t: t, remoteErr: &connection.CommandError{ExitCode: 255}, pushed: map[string][]byte{}}
	if err := runFerrySetup(t, FerrySetupRequest{Host: "worker-1"}, old, fi); err == nil || strings.Join(fi.calls, ",") != "remote-ferry" {
		t.Fatalf("%v %v", err, fi.calls)
	}
}

func TestCompanionFerrySetupPush(t *testing.T) {
	fi := &fakeInstalls{t: t, pushed: map[string][]byte{}}
	if err := runFerrySetup(t, FerrySetupRequest{Host: "worker-1", Push: true}, companion.FerryState{UV: "/x/uv"}, fi); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fi.calls, ","); got != "build-git,push-ferry:worker-1:ferry-0.2.0-py3-none-any.whl,fetch,push-baidupcs:worker-1:-" {
		t.Fatalf("calls %s", got)
	}
	f := ubuntu()
	p, err := BuildCompanionFerrySetup(FerrySetupRequest{Host: "worker-1", Push: true}, f, companion.FerryState{UV: "/x/uv"}, FerryDeps{})
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(p.JSON())
	for _, s := range []string{"into a wheel here", "uv tool install --reinstall --offline", "download " + companion.BaiduPCSURL(companion.BaiduPCSVersion, "BaiduPCS-Go-"+companion.BaiduPCSVersion+"-linux-amd64") + " here"} {
		if !strings.Contains(string(js), s) {
			t.Errorf("plan lacks %q: %s", s, js)
		}
	}
	for _, c := range []struct {
		req   FerrySetupRequest
		state companion.FerryState
		want  string
	}{
		{FerrySetupRequest{Push: true}, companion.FerryState{UV: "/x/uv"}, "same machine"},
		{FerrySetupRequest{Host: "worker-1", Push: true}, companion.FerryState{}, "has no uv"},
	} {
		if _, err := BuildCompanionFerrySetup(c.req, f, c.state, FerryDeps{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c.req, err)
		}
	}
}
