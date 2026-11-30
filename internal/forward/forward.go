// Package forward is the logic behind `lazylongarm forward` and the
// dashboard's Ports tab: it merges the named profiles in the config with the
// forwards the longarm daemon runs, and checks a forward before it starts
// (worker online, local port free, something listening on the worker).
package forward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

// Row states.
const (
	StateUp       = "up"       // running as saved
	StateDown     = "down"     // saved, not running
	StateAdHoc    = "ad-hoc"   // running, no profile
	StateConflict = "conflict" // saved, but its local port is taken by something else
)

// Row is one line of `forward ls` and the Ports tab.
type Row struct {
	Name   string `json:"name,omitempty"` // profile name; empty for ad-hoc forwards
	Worker string `json:"worker"`
	Remote string `json:"remote"`
	Local  int    `json:"local"`
	Bind   string `json:"bind,omitempty"`
	State  string `json:"state"`
	URL    string `json:"url"`
	Saved  bool   `json:"saved"`
	Since  string `json:"since,omitempty"`
	Note   string `json:"note,omitempty"`
	Path   string `json:"path,omitempty"`
}

// ID is a stable key: the profile name, else worker:local.
func (r Row) ID() string {
	if r.Name != "" {
		return r.Name
	}
	return fmt.Sprintf("%s@%d", r.Worker, r.Local)
}

// Label is what lists show: the profile name, else worker:remote.
func (r Row) Label() string {
	if r.Name != "" {
		return r.Name
	}
	return r.Worker + ":" + r.Remote
}

// Running reports whether a forward is listening for this row.
func (r Row) Running() bool { return r.State == StateUp || r.State == StateAdHoc }

// Profile is the config entry this row stands for (a new one for ad-hoc rows).
func (r Row) Profile() config.Forward {
	return config.Forward{Name: r.Name, Worker: r.Worker, Remote: r.Remote, Local: r.Local, Path: r.Path}
}

// SameRemote compares two [host:]port values, treating an empty host,
// localhost and 127.0.0.1 alike (they all mean the worker itself).
func SameRemote(a, b string) bool {
	ha, pa, ea := config.SplitRemote(a)
	hb, pb, eb := config.SplitRemote(b)
	if ea != nil || eb != nil {
		return a == b
	}
	return pa == pb && loopback(ha) == loopback(hb)
}

func loopback(h string) string {
	switch h {
	case "", "localhost", "127.0.0.1", "::1":
		return ""
	}
	return h
}

func url(local int, path string) string {
	return config.Forward{Remote: strconv.Itoa(max(local, 1)), Path: path}.URL()
}

// Merge lists profiles (in config order) and then the ad-hoc forwards (by
// local port). busy, when set, reports a local port some other program holds;
// it is consulted only for saved forwards that are not running.
func Merge(profiles []config.Forward, running []longarm.Forward, busy func(int) bool) []Row {
	used := make([]bool, len(running))
	var rows []Row
	for _, p := range profiles {
		r := Row{Name: p.Name, Worker: p.Worker, Remote: p.Remote, Local: p.LocalPort(), Saved: true, State: StateDown, Path: p.Path}
		r.URL = url(r.Local, p.Path)
		for i, f := range running {
			if f.Local != r.Local {
				continue
			}
			used[i] = true
			r.Bind, r.Since = f.Bind, f.Since
			if f.Worker == p.Worker && SameRemote(f.Remote, p.Remote) {
				r.State = StateUp
			} else {
				r.State = StateConflict
				r.Note = fmt.Sprintf("local port %d is forwarded to %s:%s", f.Local, f.Worker, f.Remote)
			}
		}
		if r.State == StateDown && busy != nil && busy(r.Local) {
			r.State = StateConflict
			r.Note = fmt.Sprintf("another program listens on local port %d", r.Local)
		}
		rows = append(rows, r)
	}
	var adhoc []Row
	for i, f := range running {
		if used[i] {
			continue
		}
		adhoc = append(adhoc, Row{Worker: f.Worker, Remote: f.Remote, Local: f.Local, Bind: f.Bind, State: StateAdHoc, URL: url(f.Local, ""), Since: f.Since})
	}
	sort.SliceStable(adhoc, func(i, j int) bool { return adhoc[i].Local < adhoc[j].Local })
	return append(rows, adhoc...)
}

// PortBusy reports whether bind:port cannot be listened on right now.
func PortBusy(bind string, port int) bool {
	if bind == "" {
		bind = "127.0.0.1"
	}
	l, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(port)))
	if err != nil {
		return true
	}
	_ = l.Close()
	return false
}

// Check is one preflight result, shaped like the hub checks.
type Check struct {
	ID     string `json:"id"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Request is a forward to start.
type Request struct {
	Name   string // profile name, if any (for messages)
	Worker string
	Remote string // [host:]port on the worker
	Local  int    // 0 = the remote port
	Bind   string // "" = 127.0.0.1
}

// LocalPort resolves Local's default.
func (r Request) LocalPort() int {
	if r.Local > 0 {
		return r.Local
	}
	_, p, _ := config.SplitRemote(r.Remote)
	return p
}

// Deps is what Preflight needs; the CLI and the dashboard pass a Longarm
// client, tests pass fakes.
type Deps struct {
	Workers func(context.Context) ([]longarm.Node, error)
	Running func(context.Context) ([]longarm.Forward, error)
	Exec    func(ctx context.Context, worker string, argv ...string) ([]byte, error)
	Busy    func(bind string, port int) bool // default PortBusy
}

// ClientDeps adapts a Longarm client.
func ClientDeps(c *longarm.Client) Deps {
	return Deps{
		Workers: func(ctx context.Context) ([]longarm.Node, error) {
			l, err := c.Workers(ctx)
			return l.Nodes, err
		},
		Running: c.Forwards,
		Exec:    c.Exec,
	}
}

// Plan is the preflight outcome.
type Plan struct {
	Request   Request  `json:"-"`
	Checks    []Check  `json:"checks"`
	AlreadyUp bool     `json:"already_up"` // the same forward runs already: nothing to do
	Blocked   bool     `json:"blocked"`    // a check failed: do not start
	Args      []string `json:"longarm_args"`
	URL       string   `json:"url"`
}

// Preflight checks req without changing anything.
func Preflight(ctx context.Context, d Deps, req Request) Plan {
	if d.Busy == nil {
		d.Busy = PortBusy
	}
	local := req.LocalPort()
	p := Plan{Request: req, Args: longarm.ForwardArgs(req.Worker, req.Remote, local, req.Bind), URL: url(local, "")}
	add := func(id, status, detail, fix string) {
		p.Checks = append(p.Checks, Check{id, status, detail, fix})
		if status == "fail" {
			p.Blocked = true
		}
	}
	host, rport, err := config.SplitRemote(req.Remote)
	if err != nil {
		add("remote", "fail", err.Error(), "give the worker's port as PORT or HOST:PORT")
		return p
	}
	if local < 1 || local > 65535 {
		add("local", "fail", fmt.Sprintf("local port %d out of range", local), "")
		return p
	}

	// 1. The worker.
	var node *longarm.Node
	nodes, err := d.Workers(ctx)
	switch {
	case err != nil:
		add("worker", "warn", "could not list workers: "+err.Error(), "")
	default:
		node = pickNode(nodes, req.Worker)
		switch {
		case node == nil:
			fix := "lazylongarm worker ls"
			if s := Suggest(req.Worker, nodes); len(s) > 0 {
				fix = "did you mean " + strings.Join(s, ", ") + "?"
			}
			add("worker", "fail", fmt.Sprintf("no worker named %q", req.Worker), fix)
		case node.State == "revoked":
			add("worker", "fail", req.Worker+" is revoked", "")
		case !node.Online:
			add("worker", "fail", req.Worker+" is offline", "start its longarmd, or check `longarm doctor`")
		default:
			add("worker", "ok", fmt.Sprintf("%s online (%s/%s, %s)", req.Worker, node.OS, node.Arch, node.Path()), "")
		}
	}

	// 2. The local port.
	running, rerr := d.Running(ctx)
	if rerr != nil {
		add("forwards", "warn", "could not list running forwards: "+rerr.Error(), "")
	}
	taken := false
	for _, f := range running {
		if f.Local != local {
			continue
		}
		taken = true
		if f.Worker == req.Worker && SameRemote(f.Remote, req.Remote) {
			p.AlreadyUp = true
			add("local", "ok", fmt.Sprintf("already forwarded: %s -> %s:%s", p.URL, f.Worker, f.Remote), "")
		} else {
			add("local", "fail", fmt.Sprintf("local port %d is already forwarded to %s:%s", local, f.Worker, f.Remote),
				fmt.Sprintf("pick another local port, or stop it: lazylongarm forward down %d", local))
		}
	}
	if !taken {
		if d.Busy(req.Bind, local) {
			add("local", "fail", fmt.Sprintf("another program listens on local port %d", local),
				fmt.Sprintf("pick another local port (lsof -nP -iTCP:%d -sTCP:LISTEN shows who)", local))
		} else {
			add("local", "ok", fmt.Sprintf("local port %d is free", local), "")
		}
	}

	// 3. Something listening on the worker (a warning only: it may start later).
	switch {
	case node == nil || !node.Online:
		add("listening", "skip", "worker not reachable", "")
	case p.AlreadyUp:
		add("listening", "skip", "already forwarded", "")
	case node.OS == "windows":
		add("listening", "skip", "not checked on Windows workers", "")
	case d.Exec == nil:
		add("listening", "skip", "not checked", "")
	default:
		h := host
		if h == "" {
			h = "127.0.0.1"
		}
		out, err := d.Exec(ctx, req.Worker, "sh", "-c", probeScript, "sh", strconv.Itoa(rport), h)
		if err != nil {
			add("listening", "warn", "could not check the worker: "+firstLine(err.Error()), "")
			break
		}
		open, proc := parseProbe(string(out))
		where := fmt.Sprintf("%s:%d on %s", h, rport, req.Worker)
		switch open {
		case "yes":
			detail := "something listens on " + where
			if proc != "" {
				detail = proc + " listens on " + where
			}
			add("listening", "ok", detail, "")
		case "no":
			add("listening", "warn", "nothing listens on "+where+" yet", "start the service there; the forward still starts and connects once it does")
		default:
			add("listening", "skip", "no nc or bash on "+req.Worker+" to check "+where, "")
		}
	}
	return p
}

// pickNode finds the worker named name. The hub keeps revoked records for
// good, and a re-enrolled machine has the same name: prefer an online record,
// then any live one, and a revoked one only when nothing else matches.
func pickNode(nodes []longarm.Node, name string) *longarm.Node {
	rank := func(n longarm.Node) int {
		switch {
		case n.Online && n.State != "revoked":
			return 3
		case n.State != "revoked":
			return 2
		}
		return 1
	}
	var best *longarm.Node
	for i := range nodes {
		if nodes[i].Name == name && (best == nil || rank(nodes[i]) > rank(*best)) {
			best = &nodes[i]
		}
	}
	return best
}

// probeScript prints open=yes|no|unknown (a TCP connect from the worker) and,
// when lsof/ss can see it, proc=<command> of the listener. A connect test, not
// lsof alone: lsof run by the worker's service account misses other users'
// processes.
const probeScript = `p=$1; h=$2
open=unknown
if command -v nc >/dev/null 2>&1; then
  if nc -z -w 2 "$h" "$p" >/dev/null 2>&1; then open=yes; else open=no; fi
elif command -v bash >/dev/null 2>&1; then
  if bash -c "exec 3<>/dev/tcp/$h/$p" >/dev/null 2>&1; then open=yes; else open=no; fi
fi
echo "open=$open"
case "$h" in 127.0.0.1|localhost|::1) ;; *) exit 0 ;; esac
if command -v lsof >/dev/null 2>&1; then
  lsof -nP -iTCP:"$p" -sTCP:LISTEN 2>/dev/null | awk 'NR>1{print "proc="$1; exit}'
elif command -v ss >/dev/null 2>&1; then
  ss -ltnpH "sport = :$p" 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/proc=\1/p' | head -n 1
fi
exit 0`

func parseProbe(out string) (open, proc string) {
	open = "unknown"
	for l := range strings.SplitSeq(out, "\n") {
		l = strings.TrimSpace(l)
		if v, ok := strings.CutPrefix(l, "open="); ok {
			open = v
		}
		if v, ok := strings.CutPrefix(l, "proc="); ok && proc == "" {
			proc = v
		}
	}
	// A listener seen by lsof/ss is proof enough when nc refused for its own
	// reasons (e.g. it only listens on IPv6).
	if open != "yes" && proc != "" {
		open = "yes"
	}
	return open, proc
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// Suggest returns worker names that match name loosely (case, spaces,
// underscores and dashes ignored), e.g. "Worker 1" for worker_1.
func Suggest(name string, nodes []longarm.Node) []string {
	want := config.Slug(name)
	var out []string
	for _, n := range nodes {
		got := config.Slug(n.Name)
		if want != "" && (got == want || strings.Contains(got, want) || strings.Contains(want, got)) && n.State != "revoked" {
			out = append(out, n.Name)
		}
	}
	return out
}

// HTTPInfo is what a quick GET of the forwarded URL saw.
type HTTPInfo struct {
	Status int    `json:"status,omitempty"`
	Title  string `json:"title,omitempty"`
	Final  string `json:"final_url,omitempty"` // after redirects
	Err    string `json:"error,omitempty"`
}

func (h HTTPInfo) String() string {
	switch {
	case h.Err != "":
		return "no HTTP answer: " + h.Err
	case h.Title != "":
		return fmt.Sprintf("HTTP %d · %s", h.Status, h.Title)
	default:
		return fmt.Sprintf("HTTP %d", h.Status)
	}
}

var titleRE = regexp.MustCompile(`(?is)<title[^>]*>\s*(.*?)\s*</title>`)

// Probe GETs u (following redirects within the same host) and reads the page
// title. Not every forward is HTTP: an error here is informational.
func Probe(ctx context.Context, u string) HTTPInfo {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return HTTPInfo{Err: err.Error()}
	}
	req.Header.Set("Accept", "text/html,*/*")
	client := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || r.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return HTTPInfo{Err: "timed out"}
		}
		return HTTPInfo{Err: firstLine(err.Error())}
	}
	defer resp.Body.Close()
	info := HTTPInfo{Status: resp.StatusCode, Final: resp.Request.URL.String()}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if m := titleRE.FindSubmatch(body); m != nil {
		info.Title = strings.Join(strings.Fields(string(m[1])), " ")
		if len(info.Title) > 80 {
			info.Title = info.Title[:80] + "…"
		}
	}
	return info
}
