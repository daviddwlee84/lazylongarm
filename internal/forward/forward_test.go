package forward

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

func TestMerge(t *testing.T) {
	profiles := []config.Forward{
		{Name: "grafana", Worker: "w1", Remote: "3000"},
		{Name: "db", Worker: "w2", Remote: "5432", Local: 15432},
		{Name: "web", Worker: "w1", Remote: "8080"},
		{Name: "taken", Worker: "w1", Remote: "9000"},
	}
	running := []longarm.Forward{
		{Bind: "127.0.0.1", Local: 3000, Worker: "w1", Remote: "localhost:3000", PID: "daemon", Since: "11-30 10:00:00"},
		{Bind: "127.0.0.1", Local: 8080, Worker: "w3", Remote: "8080", PID: "daemon"},
		{Bind: "127.0.0.1", Local: 7000, Worker: "w2", Remote: "7000", PID: "daemon"},
		{Bind: "127.0.0.1", Local: 6000, Worker: "w2", Remote: "6000", PID: "daemon"},
	}
	rows := Merge(profiles, running, func(p int) bool { return p == 9000 })
	got := []string{}
	for _, r := range rows {
		got = append(got, r.Label()+"="+r.State)
	}
	want := "grafana=up db=down web=conflict taken=conflict w2:6000=ad-hoc w2:7000=ad-hoc"
	if strings.Join(got, " ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), want)
	}
	if rows[1].URL != "http://127.0.0.1:15432/" || rows[0].Since == "" || !strings.Contains(rows[2].Note, "w3:8080") {
		t.Fatalf("%+v", rows)
	}
	if rows[4].ID() != "w2@6000" || rows[4].Saved || !rows[4].Running() || rows[1].Running() {
		t.Fatalf("%+v", rows[4])
	}
}

func TestSameRemote(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"3000", "localhost:3000", true},
		{"127.0.0.1:3000", "3000", true},
		{"db:5432", "5432", false},
		{"3000", "3001", false},
	} {
		if SameRemote(tc.a, tc.b) != tc.same {
			t.Errorf("SameRemote(%q,%q)", tc.a, tc.b)
		}
	}
}

func deps(nodes []longarm.Node, running []longarm.Forward, probe string, busy bool) Deps {
	return Deps{
		Workers: func(context.Context) ([]longarm.Node, error) { return nodes, nil },
		Running: func(context.Context) ([]longarm.Forward, error) { return running, nil },
		Exec: func(_ context.Context, _ string, argv ...string) ([]byte, error) {
			if probe == "err" {
				return nil, errors.New("boom")
			}
			return []byte(probe), nil
		},
		Busy: func(string, int) bool { return busy },
	}
}

func statuses(p Plan) string {
	var s []string
	for _, c := range p.Checks {
		s = append(s, c.ID+"="+c.Status)
	}
	return strings.Join(s, " ")
}

func TestPreflight(t *testing.T) {
	online := []longarm.Node{{Name: "worker_1", State: "revoked"}, {Name: "worker_1", Online: true, OS: "darwin", Arch: "arm64"}, {Name: "w2", Online: false}, {Name: "win", Online: true, OS: "windows"}}
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		req     Request
		d       Deps
		want    string
		blocked bool
		up      bool
	}{
		{"ok", Request{Worker: "worker_1", Remote: "3000"}, deps(online, nil, "open=yes\nproc=grafana\n", false), "worker=ok local=ok listening=ok", false, false},
		{"nothing listens", Request{Worker: "worker_1", Remote: "3000"}, deps(online, nil, "open=no\n", false), "worker=ok local=ok listening=warn", false, false},
		{"lsof wins over nc", Request{Worker: "worker_1", Remote: "3000"}, deps(online, nil, "open=no\nproc=node\n", false), "worker=ok local=ok listening=ok", false, false},
		{"no tools", Request{Worker: "worker_1", Remote: "3000"}, deps(online, nil, "open=unknown\n", false), "worker=ok local=ok listening=skip", false, false},
		{"exec fails", Request{Worker: "worker_1", Remote: "3000"}, deps(online, nil, "err", false), "worker=ok local=ok listening=warn", false, false},
		{"offline", Request{Worker: "w2", Remote: "3000"}, deps(online, nil, "", false), "worker=fail local=ok listening=skip", true, false},
		{"unknown", Request{Worker: "Worker 1", Remote: "3000"}, deps(online, nil, "", false), "worker=fail local=ok listening=skip", true, false},
		{"windows", Request{Worker: "win", Remote: "3000"}, deps(online, nil, "", false), "worker=ok local=ok listening=skip", false, false},
		{"busy", Request{Worker: "worker_1", Remote: "3000"}, deps(online, nil, "open=yes", true), "worker=ok local=fail listening=ok", true, false},
		{"already", Request{Worker: "worker_1", Remote: "3000"}, deps(online, []longarm.Forward{{Local: 3000, Worker: "worker_1", Remote: "3000"}}, "", false), "worker=ok local=ok listening=skip", false, true},
		{"other forward", Request{Worker: "worker_1", Remote: "3000"}, deps(online, []longarm.Forward{{Local: 3000, Worker: "w2", Remote: "3000"}}, "open=yes", false), "worker=ok local=fail listening=ok", true, false},
		{"bad remote", Request{Worker: "worker_1", Remote: "x"}, deps(online, nil, "", false), "remote=fail", true, false},
	} {
		p := Preflight(ctx, tc.d, tc.req)
		if statuses(p) != tc.want || p.Blocked != tc.blocked || p.AlreadyUp != tc.up {
			t.Errorf("%s: %s blocked=%v up=%v %+v", tc.name, statuses(p), p.Blocked, p.AlreadyUp, p.Checks)
		}
	}
	p := Preflight(ctx, deps(online, nil, "", false), Request{Worker: "Worker 1", Remote: "3000"})
	if !strings.Contains(p.Checks[0].Fix, "worker_1") {
		t.Fatalf("suggestion: %+v", p.Checks[0])
	}
	p = Preflight(ctx, deps(online, nil, "open=yes\nproc=grafana", false), Request{Worker: "worker_1", Remote: "3000", Local: 13000})
	if p.URL != "http://127.0.0.1:13000/" || strings.Join(p.Args, " ") != "forward --bg worker_1 3000 13000" || !strings.Contains(p.Checks[2].Detail, "grafana") {
		t.Fatalf("%+v", p)
	}
}

func TestProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		fmt.Fprint(w, "<html><head><title>\n  Grafana\n</title></head></html>")
	}))
	defer srv.Close()
	info := Probe(context.Background(), srv.URL+"/")
	if info.Status != 200 || info.Title != "Grafana" || !strings.HasSuffix(info.Final, "/login") {
		t.Fatalf("%+v", info)
	}
	if info.String() != "HTTP 200 · Grafana" {
		t.Fatal(info.String())
	}
	if bad := Probe(context.Background(), "http://127.0.0.1:1/"); bad.Err == "" {
		t.Fatalf("%+v", bad)
	}
}

func TestPortBusy(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	var port int
	fmt.Sscanf(srv.URL[strings.LastIndex(srv.URL, ":")+1:], "%d", &port)
	if !PortBusy("", port) {
		t.Fatal("listening port reported free")
	}
}
