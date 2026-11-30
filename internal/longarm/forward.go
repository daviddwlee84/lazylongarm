package longarm

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Forward is one running `longarm forward` (a row of `longarm forward --list`).
type Forward struct {
	Bind   string `json:"bind"`   // local listen address, e.g. 127.0.0.1
	Local  int    `json:"local"`  // local port
	Worker string `json:"worker"` // worker name
	Remote string `json:"remote"` // [host:]port as seen from the worker
	PID    string `json:"pid"`    // "daemon" when hosted by the longarm daemon
	Since  string `json:"since"`  // as printed (MM-DD HH:MM:SS, local time)
}

// Daemon reports whether the longarm daemon hosts this forward (it survives
// the terminal that started it).
func (f Forward) Daemon() bool { return f.PID == "daemon" }

// Forwards lists the running forwards of this user on this machine.
// `longarm forward --list` has no --json (v0.1.42), so the table is parsed by
// its header; an unexpected header is an error, never a guess.
func (c *Client) Forwards(ctx context.Context) ([]Forward, error) {
	out, err := c.Run(ctx, 15*time.Second, nil, "forward", "--list")
	if err != nil {
		return nil, err
	}
	return ParseForwardList(string(out))
}

// ParseForwardList parses `longarm forward --list` output.
func ParseForwardList(s string) ([]Forward, error) {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return nil, nil
	}
	if h := strings.Join(strings.Fields(lines[0]), " "); h != "LOCAL WORKER REMOTE PID SINCE" {
		return nil, fmt.Errorf("unexpected `longarm forward --list` header %q (lazylongarm needs an update)", h)
	}
	var out []Forward
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if len(f) < 4 {
			return nil, fmt.Errorf("unexpected `longarm forward --list` row %q", l)
		}
		host, port, err := net.SplitHostPort(f[0])
		if err != nil {
			return nil, fmt.Errorf("forward --list: local %q: %w", f[0], err)
		}
		p, err := strconv.Atoi(port)
		if err != nil {
			return nil, fmt.Errorf("forward --list: local %q: bad port", f[0])
		}
		out = append(out, Forward{Bind: host, Local: p, Worker: f[1], Remote: f[2], PID: f[3], Since: strings.Join(f[4:], " ")})
	}
	return out, nil
}

// ForwardArgs are the arguments of `longarm forward --bg`. The local port is
// always explicit: with it left out, longarm silently picks a random port
// when the remote port's number is taken locally.
func ForwardArgs(worker, remote string, local int, bind string) []string {
	args := []string{"forward", "--bg"}
	if bind != "" && bind != "127.0.0.1" {
		args = append(args, "--bind", bind)
	}
	return append(args, worker, remote, strconv.Itoa(local))
}

// ForwardStart hosts a forward in the longarm daemon and returns its URL as
// longarm printed it.
func (c *Client) ForwardStart(ctx context.Context, worker, remote string, local int, bind string) (string, error) {
	out, err := c.Run(ctx, 45*time.Second, nil, ForwardArgs(worker, remote, local, bind)...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// ForwardStop stops the forward(s) on local port ("all" for every one).
func (c *Client) ForwardStop(ctx context.Context, local string) error {
	_, err := c.Run(ctx, 15*time.Second, nil, "forward", "--stop", local)
	return err
}
