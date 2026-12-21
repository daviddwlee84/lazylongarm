// Package orca manages a foreground server through Longarm's public CLI.
// Never include process output in errors. A failed pairing can echo a link.
package orca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

type Client interface {
	Run(context.Context, time.Duration, []byte, ...string) ([]byte, error)
	Forwards(context.Context) ([]longarm.Forward, error)
	ForwardStart(context.Context, string, string, int, string) (string, error)
	ForwardStop(context.Context, string) error
	Workers(context.Context) (longarm.WorkerList, error)
	WhoAmI(context.Context) (longarm.WhoAmI, error)
}
type Server struct {
	config.OrcaServer
	Client                    Client
	Node                      longarm.Node
	Artifacts, Resources, CLI string
	Local                     func(context.Context, ...string) ([]byte, error)
}
type Report struct {
	Worker   string `json:"worker"`
	Platform string `json:"platform"`
	Runtime  string `json:"runtime"`
	Version  string `json:"version,omitempty"`
	Session  bool   `json:"session"`
	Forward  bool   `json:"forward"`
	Paired   bool   `json:"paired"`
	Ready    bool   `json:"ready"`
	Problem  string `json:"problem,omitempty"`
}

func (s *Server) Resolve(ctx context.Context) error {
	if err := s.Validate(); err != nil {
		return err
	}
	who, e := s.Client.WhoAmI(ctx)
	if e != nil {
		return errors.New("identity unavailable: check profile and longarm whoami")
	}
	list, e := s.Client.Workers(ctx)
	if e != nil {
		return errors.New("hub unavailable: check longarm worker ls and direct connectivity separately")
	}
	for _, n := range list.Nodes {
		if n.Name != s.Worker || !n.IsWorker() || n.State != "approved" {
			continue
		}
		if n.ID == "" || s.WorkerID != "" && s.WorkerID != n.ID {
			return errors.New("worker identity changed; review registration")
		}
		if n.Owner != "" && n.Owner != who.User {
			return errors.New("select the worker owner's profile")
		}
		if !n.Online {
			return errors.New("worker offline; check longarmd")
		}
		if n.OS != "linux" && n.OS != "windows" && n.OS != "darwin" {
			return errors.New("unsupported worker OS")
		}
		s.Node = n
		s.WorkerID = n.ID
		return nil
	}
	return errors.New("worker missing from selected profile")
}
func (s *Server) windows() bool { return s.Node.OS == "windows" }
func (s *Server) port() string  { return strconv.Itoa(s.Port) }
func (s *Server) session(ctx context.Context) (bool, error) {
	b, err := s.Client.Run(ctx, 30*time.Second, nil, "sessions", s.Worker, "--json")
	var body struct {
		Sessions []struct {
			Name, State, WorkerID string
			Argv                  []string
		}
	}
	if err != nil || json.Unmarshal(b, &body) != nil {
		return false, errors.New("cannot inspect Longarm sessions")
	}
	for _, r := range body.Sessions {
		if r.Name != s.Session || r.State != "JOB_STATE_RUNNING" && r.State != "running" {
			continue
		}
		if r.WorkerID != s.WorkerID || strings.Join(r.Argv, "\x00") != strings.Join(s.command(false), "\x00") {
			return false, errors.New("session name already in use by a different command or identity")
		}
		return true, nil
	}
	return false, nil
}
func (s *Server) forward(ctx context.Context) (bool, error) {
	fs, err := s.Client.Forwards(ctx)
	if err != nil {
		return false, errors.New("cannot inspect forwards")
	}
	for _, f := range fs {
		if f.Local == s.Port {
			if f.Worker != s.Worker || f.Bind != "127.0.0.1" || f.Remote != s.port() && f.Remote != "127.0.0.1:"+s.port() {
				return false, errors.New("forward conflict; choose another port")
			}
			return true, nil
		}
	}
	return false, nil
}
func (s *Server) local(ctx context.Context, args ...string) ([]byte, error) {
	if s.Local != nil {
		return s.Local(ctx, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	bin := s.CLI
	if bin == "" {
		bin = "orca"
		if runtime.GOOS == "linux" {
			bin = "orca-ide"
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = cleanEnv()
	return cmd.Output()
}
func cleanEnv() []string {
	var env []string
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "ORCA_") && !strings.HasPrefix(v, "NODE_OPTIONS=") {
			env = append(env, v)
		}
	}
	return env
}
func (s *Server) environment(ctx context.Context) (string, error) {
	b, e := s.local(ctx, "environment", "list", "--json")
	var data struct {
		OK     bool
		Result struct {
			Environments []struct {
				ID, Name  string
				Endpoints []struct{ Endpoint string }
			}
		}
	}
	if e != nil || json.Unmarshal(b, &data) != nil || !data.OK {
		return "", errors.New("cannot list environments; check local Orca CLI")
	}
	for _, env := range data.Result.Environments {
		if env.Name != s.Name && (s.Environment == "" || env.ID != s.Environment) {
			continue
		}
		if s.Environment != "" && s.Environment != env.ID {
			return "", errors.New("Orca name belongs to another pairing")
		}
		for _, ep := range env.Endpoints {
			if strings.TrimSuffix(ep.Endpoint, "/") == "ws://127.0.0.1:"+s.port() {
				return env.ID, nil
			}
		}
		return "", errors.New("Orca environment endpoint mismatch; check name and port")
	}
	return "", nil
}
func (s *Server) verify(ctx context.Context, id string) error {
	b, e := s.local(ctx, "--environment", id, "project", "list", "--json")
	var data struct{ OK bool }
	if e != nil || json.Unmarshal(b, &data) != nil || !data.OK {
		return errors.New("authenticated project query failed; check the server and pairing")
	}
	return nil
}
func (s *Server) Inspect(ctx context.Context) Report {
	r := Report{Worker: s.Worker, Runtime: s.Runtime, Version: s.Version}
	err := func() error {
		if e := s.Resolve(ctx); e != nil {
			// The daemon can retain a listener and Orca can retain an endpoint even while the worker is offline.
			r.Forward, _ = s.forward(ctx)
			id, _ := s.environment(ctx)
			r.Paired = id != ""
			return e
		}
		r.Platform = s.Node.OS + "/" + s.Node.Arch
		if e := s.Probe(ctx); e != nil {
			return e
		}
		r.Runtime = s.Runtime
		r.Version = s.Version
		var e error
		r.Session, e = s.session(ctx)
		if e != nil {
			return e
		}
		r.Forward, e = s.forward(ctx)
		if e != nil {
			return e
		}
		id, e := s.environment(ctx)
		if e != nil {
			return e
		}
		r.Paired = id != ""
		if !r.Session || !r.Forward {
			return errors.New("missing session or forward; run up for a managed server or setup for a new one")
		}
		if !r.Paired {
			return errors.New("missing pairing; run setup")
		}
		if e = s.verify(ctx, id); e != nil {
			return e
		}
		s.Environment = id
		r.Ready = true
		return nil
	}()
	if err != nil {
		r.Problem = err.Error()
	}
	return r
}
func (s *Server) Start(ctx context.Context) error {
	ok, e := s.session(ctx)
	if e != nil || ok {
		return e
	}
	if s.Adopted && s.Runtime != "legacy" {
		return errors.New("external session stopped; start it on the worker")
	}
	if err := s.checkPort(ctx); err != nil {
		return err
	}
	args := []string{"session", "start", s.Worker, "-s", s.Session, "--json", "--agent-auth", "none", "--"}
	if _, e = s.Client.Run(ctx, time.Minute, nil, append(args, s.command(false)...)...); e != nil {
		return errors.New("session start failed; check the worker runtime and session name")
	}
	return nil
}
func (s *Server) Forward(ctx context.Context) error {
	ok, e := s.forward(ctx)
	if e != nil {
		return e
	}
	if !ok {
		ln, e := net.Listen("tcp4", "127.0.0.1:"+s.port())
		if e != nil {
			return errors.New("local port busy; choose another port")
		}
		ln.Close()
		if _, e = s.Client.ForwardStart(ctx, s.Worker, s.port(), s.Port, "127.0.0.1"); e != nil {
			return errors.New("could not create loopback forward")
		}
	}
	return s.wait(ctx)
}
func (s *Server) Down(ctx context.Context) error {
	if s.Adopted {
		return errors.New("adopted server is externally owned; remove only forgets the registration")
	}
	live, e := s.session(ctx)
	if e != nil {
		return e
	}
	ok, e := s.forward(ctx)
	if e != nil {
		return e
	}
	if ok {
		if e = s.Client.ForwardStop(ctx, s.port()); e != nil {
			return errors.New("forward stop failed")
		}
	}
	if live {
		if _, e = s.Client.Run(ctx, 45*time.Second, nil, "session", "stop", s.Worker, "-s", s.Session, "--grace", "8s", "--json"); e != nil {
			return errors.New("session stop failed")
		}
	}
	return nil
}
func (s *Server) Pair(ctx context.Context) error {
	id, e := s.environment(ctx)
	if e != nil {
		return e
	}
	if id == "" {
		if e = s.exchange(ctx); e != nil {
			return e
		}
		id, e = s.environment(ctx)
		if e != nil {
			return e
		}
		if id == "" {
			return errors.New("pairing not saved; check Remote hosts > Servers")
		}
	}
	if e = s.verify(ctx, id); e != nil {
		return e
	}
	s.Environment = id
	return nil
}
func (s *Server) paths() (string, string) {
	home, _ := os.UserHomeDir()
	res := s.Resources
	cache := s.Artifacts
	if res == "" {
		switch runtime.GOOS {
		case "darwin":
			res = "/Applications/Orca.app/Contents/Resources"
		case "windows":
			res = filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Orca", "resources")
		default:
			res = "/opt/Orca/resources"
		}
	}
	if cache == "" {
		d, _ := os.UserConfigDir()
		if d == "" {
			d = home
		}
		cache = filepath.Join(d, "orca", "orcad-artifacts")
	}
	return res, cache
}

// The published environment add flag would expose the offer to ps. Invoke
// the same CLI entry point with an in-memory argument, read from stdin.
func (s *Server) exchange(ctx context.Context) error {
	res, _ := s.paths()
	entry := filepath.Join(res, "app.asar.unpacked", "out", "cli", "index.js")
	if _, e := os.Stat(entry); e != nil {
		return errors.New("need the desktop JS CLI for private pairing; use Add server manually then retry")
	}
	b, e := s.ssh(ctx, s.command(true), nil, 75*time.Second)
	if e != nil {
		return errors.New("could not request a private pairing offer")
	}
	var offer struct{ Result struct{ PairingURL string } }
	if json.Unmarshal(b, &offer) != nil || !strings.HasPrefix(offer.Result.PairingURL, "orca://pair?") {
		return errors.New("unsupported pairing response; use Add server manually")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "-e", `const code=require("fs").readFileSync(0,"utf8");require(process.argv[1]).main(["environment","add","--name",process.argv[2],"--pairing-code",code,"--json"]).catch(()=>process.exitCode=1)`, entry, s.Name)
	cmd.Env = cleanEnv()
	cmd.Stdin = strings.NewReader(offer.Result.PairingURL)
	if cmd.Run() != nil {
		return fmt.Errorf("private pairing failed; verify Node and the local desktop CLI")
	}
	return nil
}

func (s *Server) Preflight(ctx context.Context, existing bool) error {
	live, e := s.session(ctx)
	if e != nil {
		return e
	}
	active, e := s.forward(ctx)
	if e != nil {
		return e
	}
	id, e := s.environment(ctx)
	if e != nil {
		return e
	}
	if !existing && (live || active || id != "") {
		return errors.New("existing session, forward or pairing; use adopt or select a different name, session and port")
	}
	if !live {
		if err := s.checkPort(ctx); err != nil {
			return err
		}
	}
	if !active {
		ln, e := net.Listen("tcp4", "127.0.0.1:"+s.port())
		if e != nil {
			return errors.New("port already occupied")
		}
		ln.Close()
	}
	return nil
}
