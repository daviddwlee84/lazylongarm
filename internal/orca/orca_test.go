package orca

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

type fake struct {
	Client
	s        *Server
	listener string
	writes   int
	conflict bool
}

func (f *fake) WhoAmI(context.Context) (longarm.WhoAmI, error) {
	return longarm.WhoAmI{User: "owner"}, nil
}
func (f *fake) Workers(context.Context) (longarm.WorkerList, error) {
	return longarm.WorkerList{Nodes: []longarm.Node{f.s.Node}}, nil
}
func (f *fake) Forwards(context.Context) ([]longarm.Forward, error) {
	v := longarm.Forward{Worker: "builder", Local: 18080, Remote: "18080", Bind: "127.0.0.1"}
	if f.conflict {
		v.Worker = "other"
	}
	return []longarm.Forward{v}, nil
}
func (f *fake) Run(_ context.Context, _ time.Duration, _ []byte, a ...string) ([]byte, error) {
	switch a[0] {
	case "sessions":
		return json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "orca-test", "workerID": "node", "state": "running", "argv": f.s.command(false)}}})
	case "ssh":
		if f.listener != "" {
			return []byte(f.listener), nil
		}
		return []byte("bundle"), nil
	}
	f.writes++
	return nil, errors.New("private-value")
}
func fixture() (*Server, *fake) {
	s := &Server{OrcaServer: config.OrcaServer{Hub: "test", Worker: "builder", WorkerID: "node", Session: "orca-test", Port: 18080, Name: "demo", Runtime: "bundle"}, Node: longarm.Node{ID: "node", Name: "builder", Owner: "owner", OS: "windows", Arch: "arm64", Online: true, State: "approved"}}
	f := &fake{s: s}
	s.Client = f
	s.Local = func(_ context.Context, a ...string) ([]byte, error) {
		if a[0] == "environment" {
			return []byte(`{"ok":true,"result":{"environments":[{"id":"saved","name":"demo","endpoints":[{"endpoint":"ws://127.0.0.1:18080"}]}]}}`), nil
		}
		if a[1] == "saved" {
			return []byte(`{"ok":true}`), nil
		}
		return nil, errors.New("private-value")
	}
	return s, f
}
func TestReuseAndOwnership(t *testing.T) {
	s, f := fixture()
	ctx := context.Background()
	for range 2 {
		if r := s.Inspect(ctx); !r.Ready || !r.Paired || s.Environment != "saved" {
			t.Fatal(r)
		}
		if s.Start(ctx) != nil || s.Pair(ctx) != nil || f.writes != 0 {
			t.Fatal("changed a working service")
		}
	}
	if s.Preflight(ctx, false) == nil {
		t.Fatal("claimed existing resources")
	}
	s.Adopted = true
	if s.Down(ctx) == nil || f.writes != 0 {
		t.Fatal("stopped external session")
	}
	s.WorkerID = "other"
	if s.Resolve(ctx) == nil {
		t.Fatal("worker identity drift")
	}
}
func TestConflictsAndRedaction(t *testing.T) {
	s, f := fixture()
	ctx := context.Background()
	f.conflict = true
	if s.Down(ctx) == nil || f.writes != 0 {
		t.Fatal("changed unrelated forward")
	}
	f.conflict = false
	f.listener = "18080\r\n"
	if s.checkPort(ctx) == nil {
		t.Fatal("missed busy port")
	}
	f.listener = ""
	s.Local = func(context.Context, ...string) ([]byte, error) {
		return []byte("private-value"), errors.New("private-value")
	}
	r := s.Inspect(ctx)
	if r.Ready || r.Problem == "" || strings.Contains(r.Problem, "private-value") {
		t.Fatal("unsafe report")
	}
	s.Resources = t.TempDir()
	s.Artifacts = t.TempDir()
	if _, err := s.packageWindows(ctx); err == nil {
		t.Fatal("missing manifest accepted")
	}
}
