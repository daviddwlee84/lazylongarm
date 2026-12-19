// Package mount manages Finder volumes without changing the worker or ssh config.
package mount

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/config"
)

type Spec struct {
	Hub       string `json:"hub"`
	Worker    string `json:"worker"`
	Path      string `json:"path"`
	Backend   string `json:"backend"`
	Alias     string `json:"alias"`
	ConfigDir string `json:"config_dir"`
	Identity  string `json:"identity"`
	RW        bool   `json:"rw"`
}
type Session struct {
	ID       string `json:"id"`
	Spec     Spec   `json:"spec"`
	State    string `json:"state"`
	Location string `json:"location"`
	Problem  string `json:"problem,omitempty"`
}

// Only the runtime directory name and public session metadata are persisted.
type receipt struct {
	Session
	Runtime string
}
type reply struct {
	Session  Session
	Error    string
	password string // separate login frame, never serialized
}

func (s Spec) id() string {
	b, _ := json.Marshal([4]string{s.Hub, s.Worker, s.Path, s.Backend})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
func rootDir() (string, error) {
	dir, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mounts"), nil
}
func validID(id string) bool { _, err := hex.DecodeString(id); return len(id) == 16 && err == nil }
func readReceipt(id string) (receipt, error) {
	var r receipt
	if !validID(id) {
		return r, errors.New("invalid mount ID; see mount ls")
	}
	root, err := rootDir()
	if err != nil {
		return r, err
	}
	b, err := os.ReadFile(filepath.Join(root, id, "session.json"))
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(b, &r); err != nil || r.ID != id || r.Spec.id() != id || filepath.Dir(r.Runtime) != "/tmp" || !strings.HasPrefix(filepath.Base(r.Runtime), "lla-") {
		return receipt{}, errors.New("invalid mount record")
	}
	return r, nil
}
func privateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 || int(fi.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return fmt.Errorf("not a private directory: %s", dir)
	}
	return nil
}
func rpc(ctx context.Context, r receipt, action string) (reply, error) {
	var response reply
	if err := privateDir(r.Runtime); err != nil {
		return response, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", filepath.Join(r.Runtime, "control"))
	if err != nil {
		return response, err
	}
	defer conn.Close()
	deadline := time.Now().Add(25 * time.Second)
	if dt, ok := ctx.Deadline(); ok && dt.Before(deadline) {
		deadline = dt
	}
	conn.SetDeadline(deadline)
	if err = json.NewEncoder(conn).Encode([2]string{r.ID, action}); err != nil {
		return response, err
	}
	input := bufio.NewReader(io.LimitReader(conn, 65536))
	frame, err := input.ReadBytes('\n')
	if err != nil {
		return response, err
	}
	if err = json.Unmarshal(frame, &response); err != nil {
		return response, err
	}
	if response.Session.ID != r.ID || response.Session.Spec != r.Spec {
		return reply{}, errors.New("mount session identity changed")
	}
	if response.Error != "" {
		return response, errors.New(response.Error)
	}
	if action == "login" {
		line, err := input.ReadString('\n')
		if err != nil || len(line) < 2 {
			return reply{}, errors.New("temporary login unavailable")
		}
		response.password = strings.TrimSuffix(line, "\n")
	}
	return response, nil
}
func request(ctx context.Context, id, action string) (reply, error) {
	if runtime.GOOS != "darwin" {
		return reply{}, errors.New("Finder mounts require macOS")
	}
	r, err := readReceipt(id)
	if err != nil {
		return reply{}, err
	}
	return rpc(ctx, r, action)
}
func Close(ctx context.Context, id string) error { _, err := request(ctx, id, "close"); return err }
func Login(ctx context.Context, id string) (string, string, error) {
	resp, err := request(ctx, id, "login")
	if err != nil {
		return "", "", err
	}
	return "finder", resp.password, nil
}
func Reveal(ctx context.Context, id string) error {
	resp, err := request(ctx, id, "status")
	if err != nil {
		return err
	}
	s := resp.Session
	if s.State != "waiting" && s.State != "mounted" {
		return fmt.Errorf("mount %s is %s: %s", id, s.State, s.Problem)
	}
	if s.Spec.Backend == "nfs" {
		return exec.CommandContext(ctx, "/usr/bin/open", s.Location).Run()
	}
	var list []volume
	if s.State == "mounted" {
		list, err = volumes()
		if err != nil {
			return err
		}
	}
	args, err := finderArgs(s, list)
	if err != nil {
		return err
	}
	return exec.CommandContext(ctx, "/usr/bin/open", args...).Run()
}

// An HTTP URL can be handed off to the default browser even with -a Finder.
func finderArgs(s Session, list []volume) ([]string, error) {
	if s.State == "waiting" {
		return []string{"-a", "Finder"}, nil
	}
	v, err := findVolume(s, volume{}, list)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(v.path) {
		return nil, fmt.Errorf("WebDAV volume no longer mounted; check mount ls")
	}
	return []string{v.path}, nil
}

func List() ([]Session, error) {
	root, err := rootDir()
	if err != nil {
		return nil, err
	}
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return []Session{}, nil
	}
	if err != nil {
		return nil, err
	}
	list := []Session{}
	for _, d := range dirs {
		if !d.IsDir() || !validID(d.Name()) {
			continue
		}
		r, err := readReceipt(d.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		res, err := rpc(ctx, r, "status")
		cancel()
		if err == nil {
			list = append(list, res.Session)
			continue
		}
		r.State = "unknown"
		r.Problem = "manager unavailable; check the volume before reopening"
		if r.Spec.RW {
			r.State = "recovery"
			r.Problem = "cache retained; reopen with the same client, path and --rw"
		}
		list = append(list, r.Session)
	}
	return list, nil
}

// Open starts a separate process group. Only startup status travels over
// stdout. Long-lived control and interactive login use a private Unix socket.
func Open(ctx context.Context, s Spec) (Session, error) {
	if runtime.GOOS != "darwin" {
		return Session{}, errors.New("Finder mounts require macOS")
	}
	if r, err := readReceipt(s.id()); err == nil {
		if r.Spec != s {
			return Session{}, errors.New("different client or access mode; inspect mount ls and close the existing session first")
		}
		if resp, err := rpc(ctx, r, "status"); err == nil {
			if resp.Session.State == "mounted" || resp.Session.State == "waiting" {
				return resp.Session, nil
			}
			return resp.Session, fmt.Errorf("session is %s: %s", resp.Session.State, resp.Session.Problem)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return Session{}, err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return Session{}, err
	}
	cmd := exec.Command(exe, "_finder-session")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Use a real pipe for stdin: Cmd's copy goroutine otherwise needs Wait.
	in, w, err := os.Pipe()
	if err != nil {
		return Session{}, err
	}
	defer in.Close()
	defer w.Close()
	cmd.Stdin = in
	out, err := cmd.StdoutPipe()
	if err != nil {
		return Session{}, err
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		return Session{}, err
	}
	in.Close()
	go cmd.Wait()
	if _, err = io.Copy(w, bytes.NewReader(b)); err != nil {
		return Session{}, err
	}
	w.Close()
	ready := make(chan reply, 1)
	go func() {
		var r reply
		if json.NewDecoder(out).Decode(&r) != nil {
			r.Error = "mount manager exited before reporting readiness"
		}
		ready <- r
	}()
	select {
	case r := <-ready:
		if r.Error != "" {
			return r.Session, errors.New(r.Error)
		}
		return r.Session, nil
	case <-ctx.Done():
		cmd.Process.Signal(os.Interrupt)
		return Session{ID: s.id(), Spec: s}, ctx.Err()
	case <-time.After(45 * time.Second):
		cmd.Process.Signal(os.Interrupt)
		return Session{ID: s.id(), Spec: s}, errors.New("mount timed out; check mount ls")
	}
}
