package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeLongarm puts a `longarm` on PATH that keeps forwards in a state file
// and knows two workers (w1 online, w2 offline).
func fakeLongarm(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "forwards")
	script := `#!/bin/sh
state="` + state + `"
touch "$state"
case "$1 $2" in
"worker ls")
  echo '{"nodes":[{"name":"w1","online":true,"os":"linux","arch":"amd64","state":"active"},{"name":"w2","online":false,"state":"active"}]}' ;;
"forward --list")
  echo "LOCAL  WORKER  REMOTE  PID  SINCE"
  while read -r l w r; do echo "127.0.0.1:$l  $w  $r  daemon  11-30 10:00:00"; done < "$state" ;;
"forward --bg")
  shift 2
  if [ "$1" = "--bind" ]; then shift 2; fi
  echo "$3 $1 $2" >> "$state"
  echo "http://127.0.0.1:$3/" ;;
"forward --stop")
  if [ "$3" = all ]; then : > "$state"; else grep -v "^$3 " "$state" > "$state.new"; mv "$state.new" "$state"; fi ;;
exec*)
  printf 'open=yes\nproc=fakesvc\n' ;;
*) echo "fake longarm: $*" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "longarm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// freePort returns a port nothing listens on right now.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// runWith runs lazylongarm against one config file across calls.
func runFwd(t *testing.T, cfg string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	deps := Dependencies{Terminal: func(io.Reader, io.Writer) bool { return false }}
	code := execute(context.Background(), append([]string{"--config", cfg, "--color", "never"}, args...), strings.NewReader(""), &out, &errb, deps)
	return code, out.String(), errb.String()
}

func TestForwardLifecycle(t *testing.T) {
	fakeLongarm(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(freePort(t))

	// Checks fail before anything starts.
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "W1", port); code != 1 || !strings.Contains(errOut, "did you mean w1?") {
		t.Fatalf("unknown worker: %d %s", code, errOut)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "w2", port); code != 1 || !strings.Contains(errOut, "offline") {
		t.Fatalf("offline worker: %d %s", code, errOut)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "w1"); code != 2 || !strings.Contains(errOut, "give the worker and its port") {
		t.Fatalf("non-TTY without port: %d %s", code, errOut)
	}

	// Dry run: checks and the exact command, nothing started.
	code, out, _ := runFwd(t, cfg, "--json", "forward", "start", "w1", port, "--dry-run")
	var res forwardResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res.Started || strings.Join(res.Plan.Args, " ") != "forward --bg w1 "+port+" "+port {
		t.Fatalf("dry run: %d %s", code, out)
	}
	if !strings.Contains(out, "fakesvc listens") {
		t.Fatalf("listener not reported: %s", out)
	}

	// Start and save; a second start is a no-op.
	if code, out, errOut := runFwd(t, cfg, "forward", "start", "w1", port, "--save", "svc", "--path", "/login"); code != 0 || strings.TrimSpace(out) != "http://127.0.0.1:"+port+"/login" {
		t.Fatalf("start: %d %q %s", code, out, errOut)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "w1", port); code != 0 || !strings.Contains(errOut, "Already forwarding") {
		t.Fatalf("second start: %d %s", code, errOut)
	}
	// Another worker on the same local port is refused.
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "w1", "9", port); code != 1 || !strings.Contains(errOut, "already forwarded to w1") {
		t.Fatalf("conflict: %d %s", code, errOut)
	}

	lsState := func() string {
		t.Helper()
		code, out, errOut := runFwd(t, cfg, "--json", "forward", "ls")
		var rep struct {
			Forwards []struct{ Name, State string }
		}
		if code != 0 || json.Unmarshal([]byte(out), &rep) != nil {
			t.Fatalf("ls: %d %s %s", code, out, errOut)
		}
		var s []string
		for _, f := range rep.Forwards {
			s = append(s, f.Name+"="+f.State)
		}
		return strings.Join(s, " ")
	}
	if got := lsState(); got != "svc=up" {
		t.Fatalf("after start: %s", got)
	}
	if code, out, _ := runFwd(t, cfg, "forward", "down", "svc"); code != 0 || !strings.Contains(out, "stopped svc") {
		t.Fatalf("down: %d %s", code, out)
	}
	if got := lsState(); got != "svc=down" {
		t.Fatalf("after down: %s", got)
	}
	if code, out, errOut := runFwd(t, cfg, "forward", "up"); code != 0 || !strings.Contains(out, "svc") || !strings.Contains(out, "started") {
		t.Fatalf("up: %d %s %s", code, out, errOut)
	}
	if code, out, _ := runFwd(t, cfg, "forward", "up", "svc"); code != 0 || !strings.Contains(out, "already-up") {
		t.Fatalf("up again: %d %s", code, out)
	}
	if code, out, _ := runFwd(t, cfg, "forward", "rm", "svc"); code != 0 || !strings.Contains(out, "removed svc (stopped)") {
		t.Fatalf("rm: %d %s", code, out)
	}
	if got := lsState(); got != "" {
		t.Fatalf("after rm: %s", got)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "up"); code != 2 || !strings.Contains(errOut, "no saved forwards") {
		t.Fatalf("up without profiles: %d %s", code, errOut)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "w1", port, "--save", "Bad Name"); code != 2 || !strings.Contains(errOut, "bad-name") {
		t.Fatalf("bad save name: %d %s", code, errOut)
	}
}
