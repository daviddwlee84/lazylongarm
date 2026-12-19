package mount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"golang.org/x/sys/unix"
)

type volume struct {
	kind, source, path string
	fsid               [2]int32
}

func findVolume(s Session, prior volume, list []volume) (volume, error) {
	var found volume
	for _, v := range list {
		if s.Spec.Backend == "nfs" {
			if v.path != s.Location {
				continue
			}
			if v.kind != "nfs" || (v.source != "localhost:/" && v.source != "127.0.0.1:/") {
				return volume{}, errors.New("another filesystem occupies this mount point")
			}
		} else {
			if v.kind != "webdav" {
				continue
			}
			u, err := url.Parse(v.source)
			if err != nil {
				continue
			}
			u.User = nil
			if strings.TrimSuffix(u.String(), "/") != strings.TrimSuffix(s.Location, "/") {
				continue
			}
		}
		if found.path != "" || prior.path != "" && prior != v {
			return volume{}, errors.New("volume changed or ambiguous; eject in Finder")
		}
		found = v
	}
	return found, nil
}

type manager struct {
	receipt
	dir     string
	lock    *os.File
	control net.Listener
	dav     *gateway
	child   *exec.Cmd
	exited  chan struct{}
	mounted volume
}

func (m *manager) record() error {
	b, err := json.Marshal(m.receipt)
	if err != nil {
		return err
	}
	return companion.WriteFileAtomic(filepath.Join(m.dir, "session.json"), b, 0600, 0700)
}
func (m *manager) reserve() error {
	root, err := rootDir()
	if err != nil {
		return err
	}
	m.dir = filepath.Join(root, m.ID)
	if err = os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	for _, dir := range []string{root, m.dir} {
		if err := privateDir(dir); err != nil {
			return err
		}
	}
	m.lock, err = os.OpenFile(filepath.Join(m.dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = unix.Flock(int(m.lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("mount already starting or active; inspect mount ls")
	}
	old, err := readReceipt(m.ID)
	if err == nil {
		if old.Spec != m.Spec {
			return errors.New("refusing to reuse another client's mount or cache")
		}
		list, err := volumes()
		if err != nil {
			return err
		}
		if v, err := findVolume(old.Session, volume{}, list); err != nil || v.path != "" {
			return errors.New("old mount still present; inspect it before reopening")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Darwin has a short sockaddr_un limit, independent of XDG_STATE_HOME.
	m.Runtime, err = os.MkdirTemp("/tmp", "lla-")
	if err != nil {
		return err
	}
	m.control, err = net.Listen("unix", filepath.Join(m.Runtime, "control"))
	return err
}
func (m *manager) cleanup() {
	if m.dav != nil {
		m.dav.server.Close()
	}
	if m.control != nil {
		m.control.Close()
	}
	if m.Runtime != "" {
		for _, n := range []string{"rc", "dav", "known_hosts"} {
			os.Remove(filepath.Join(m.Runtime, n))
		}
		os.Remove(m.Runtime)
	}
	if m.lock != nil {
		m.lock.Close()
	}
}
func (m *manager) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "rclone", args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RCLONE_") && !strings.HasPrefix(kv, "LONGARM_CONFIG_DIR=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "RCLONE_CONFIG=/dev/null", "LONGARM_CONFIG_DIR="+m.Spec.ConfigDir)
	return cmd
}
func (m *manager) start(ctx context.Context, remote []string) error {
	var args []string
	if m.Spec.Backend == "nfs" {
		point, err := os.MkdirTemp(m.Runtime, "volume-")
		if err != nil {
			return err
		}
		m.Location, err = filepath.EvalSymlinks(point)
		if err != nil {
			return err
		}
		args = []string{"nfsmount", remote[0], m.Location, "--addr", "127.0.0.1:0"}
	} else {
		args = []string{"serve", "webdav", remote[0], "--addr", "unix://" + filepath.Join(m.Runtime, "dav")}
	}
	args = append(args, remote[1:]...)
	args = append(args, "--rc", "--rc-addr", "unix://"+filepath.Join(m.Runtime, "rc"), "--contimeout", "10s", "--timeout", "30s")
	if m.Spec.RW {
		args = append(args, "--vfs-cache-mode", "writes", "--cache-dir", filepath.Join(m.dir, "cache-"+m.Spec.Identity))
	} else {
		args = append(args, "--read-only")
	}
	m.State = "starting"
	if err := m.record(); err != nil {
		return err
	}
	// The child inherits the session lock so a supervisor crash cannot let a
	// second writer into its cache. Never signal a PID recovered from disk.
	m.child = m.command(context.Background(), args...)
	m.child.ExtraFiles = []*os.File{m.lock}
	if err := m.child.Start(); err != nil {
		return err
	}
	m.exited = make(chan struct{})
	go func() { m.child.Wait(); close(m.exited) }()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	var last error
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("mount startup: %w (last readiness check: %v)", ctx.Err(), last)
		case <-m.exited:
			return errors.New("rclone exited during startup; check mount doctor and backend support")
		case <-tick.C:
			last = checkVFS(m.Runtime, m.Spec.RW)
			if last != nil {
				continue
			}
			if m.Spec.Backend == "nfs" {
				list, err := volumes()
				if err != nil {
					return err
				}
				v, err := findVolume(m.Session, volume{}, list)
				if err != nil {
					return err
				}
				if v.path == "" {
					continue
				}
				m.mounted = v
				m.State = "mounted"
			} else {
				if _, err := os.Stat(filepath.Join(m.Runtime, "dav")); err != nil {
					continue
				}
				var err error
				m.dav, m.Location, err = serveDAV(m.Runtime, m.Spec.RW)
				if err != nil {
					return err
				}
				m.State = "waiting"
			}
			return m.record()
		}
	}
}

func (m *manager) stopChild() error {
	if m.exited == nil {
		return nil
	}
	select {
	case <-m.exited:
		return nil
	default:
	}
	if err := m.child.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	select {
	case <-m.exited:
		return nil
	case <-time.After(6 * time.Second):
		return errors.New("rclone is still stopping; inspect mount ls")
	}
}
func (m *manager) forget() {
	os.Remove(filepath.Join(m.dir, "session.json"))
	if m.Spec.Backend == "nfs" && m.Location != "" {
		os.Remove(m.Location)
	}
}

// observe detects a Finder Eject independently of the CLI's lifetime.
func (m *manager) observe() (bool, error) {
	list, err := volumes()
	if err != nil {
		return false, err
	}
	v, err := findVolume(m.Session, m.mounted, list)
	if err != nil {
		return false, err
	}
	if v.path == "" {
		return m.mounted.path != "", nil
	}
	m.mounted = v
	m.State = "mounted"
	return false, nil
}
func (m *manager) drain() error {
	m.State = "draining"
	if m.dav != nil && !m.dav.beginDrain() {
		return errors.New("requests still in progress")
	}
	if m.Spec.RW {
		if err := checkVFS(m.Runtime, true); err != nil {
			return err
		}
	}
	if err := m.stopChild(); err != nil {
		return err
	}
	m.forget()
	return nil
}
func (m *manager) closeVolume() error {
	if m.State != "draining" {
		ejected, err := m.observe()
		if err != nil {
			return err
		}
		if !ejected && m.mounted.path != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := exec.CommandContext(ctx, "/sbin/umount", m.mounted.path).Run(); err != nil {
				return fmt.Errorf("could not unmount; close open files or eject in Finder: %w", err)
			}
			if gone, err := m.observe(); err != nil || !gone {
				return errors.New("unmount not yet confirmed")
			}
		}
	}
	return m.drain()
}
func (m *manager) handle(c net.Conn) bool {
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	var req [2]string
	if json.NewDecoder(io.LimitReader(c, 256)).Decode(&req) != nil || req[0] != m.ID {
		return false
	}
	r := reply{}
	var err error
	switch req[1] {
	case "login":
		if m.dav == nil || m.State == "draining" {
			err = errors.New("no active WebDAV login")
		} else {
			r.password = m.dav.password
		}
	case "close":
		err = m.closeVolume()
	case "status":
	default:
		return false
	}
	if err != nil {
		r.Error = err.Error()
	}
	r.Session = m.Session
	if err := json.NewEncoder(c).Encode(r); err == nil && r.password != "" {
		fmt.Fprintln(c, r.password)
	}
	return req[1] == "close" && err == nil
}
func (m *manager) run(ctx context.Context) {
	requests := make(chan net.Conn)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			c, err := m.control.Accept()
			if err != nil {
				return
			}
			select {
			case requests <- c:
			case <-done:
				c.Close()
				return
			}
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	stop := ctx.Done()
	for {
		select {
		case c := <-requests:
			if m.handle(c) {
				return
			}
		case <-stop:
			stop = nil
			if err := m.closeVolume(); err == nil {
				return
			} else {
				m.Problem = err.Error()
			}
		case <-m.exited:
			if m.Spec.Backend == "nfs" {
				if gone, err := m.observe(); err == nil && gone {
					m.forget()
				}
			}
			return
		case <-tick.C:
			if m.State != "draining" {
				gone, err := m.observe()
				if err != nil {
					m.Problem = err.Error()
					continue
				}
				if !gone {
					continue
				}
			}
			if err := m.drain(); err == nil {
				return
			} else {
				m.Problem = err.Error()
			}
		}
	}
}
func (m *manager) launch(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return errors.New("Finder mounts require macOS")
	}
	if err := Recheck(m.Spec); err != nil {
		return err
	}
	if err := m.reserve(); err != nil {
		return err
	}
	hosts, err := sessionHosts(ctx, m.Spec, m.Runtime)
	if err != nil {
		return err
	}
	remote := SFTPArgs(m.Spec, hosts)
	probe := m.command(ctx, append([]string{"lsf", "--max-depth", "1", "--retries", "1"}, remote...)...)
	if err := runSFTP(ctx, probe); err != nil {
		return err
	}
	return m.start(ctx, remote)
}
func Supervise(ctx context.Context) int {
	m := &manager{}
	defer m.cleanup()
	if json.NewDecoder(io.LimitReader(os.Stdin, 32768)).Decode(&m.Spec) != nil {
		return 1
	}
	m.ID = m.Spec.id()
	startup, cancel := context.WithTimeout(ctx, 35*time.Second)
	err := m.launch(startup)
	cancel()
	r := reply{Session: m.Session}
	if err != nil {
		r.Error = err.Error()
		if m.State != "" {
			if stopErr := m.stopChild(); stopErr == nil && !m.Spec.RW {
				m.forget()
			}
		}
	}
	writeErr := json.NewEncoder(os.Stdout).Encode(r)
	os.Stdout.Close()
	if err != nil {
		return 1
	}
	if writeErr != nil {
		if m.closeVolume() == nil {
			return 1
		}
	}
	m.run(ctx)
	return 0
}
