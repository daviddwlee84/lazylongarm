package mount

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestVolumeIdentity(t *testing.T) {
	s := Session{Location: "/tmp/mnt", Spec: Spec{Backend: "nfs"}}
	v := volume{"nfs", "localhost:/", s.Location, [2]int32{1, 2}}
	if got, err := findVolume(s, volume{}, []volume{v}); err != nil || got != v {
		t.Fatal(got, err)
	}
	another := v
	another.fsid[0]++
	if _, err := findVolume(s, v, []volume{another}); err == nil {
		t.Fatal("accepted replaced volume")
	}
	if got, err := findVolume(s, v, nil); err != nil || got.path != "" {
		t.Fatal("missed eject")
	}
	s.Spec.Backend = "webdav"
	s.Location = "http://127.0.0.1:65432/"
	v = volume{"webdav", "http://finder@127.0.0.1:65432", "/Volumes/test", [2]int32{1, 2}}
	if got, err := findVolume(s, volume{}, []volume{v}); err != nil || got != v {
		t.Fatal(got, err)
	}
	if _, err := findVolume(s, v, []volume{v, v}); err == nil {
		t.Fatal("accepted ambiguous WebDAV volume")
	}
}
func TestGatewayDraining(t *testing.T) {
	g := &gateway{password: "test"}
	started, release := make(chan struct{}), make(chan struct{})
	handler := g.handler("localhost", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("forwarded login")
		}
		close(started)
		<-release
	}))
	run := func(auth bool) int {
		r := httptest.NewRequest("PUT", "http://localhost/file", nil)
		if auth {
			r.SetBasicAuth("finder", g.password)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if run(false) != 401 {
		t.Fatal("no challenge")
	}
	done := make(chan int, 1)
	go func() { done <- run(true) }()
	<-started
	if g.beginDrain() {
		t.Fatal("lost active upload")
	}
	if run(true) != 503 {
		t.Fatal("new upload while draining")
	}
	close(release)
	if <-done != 200 || !g.beginDrain() {
		t.Fatal("drain did not finish")
	}
}
func TestReserve(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := Spec{Hub: "home", Worker: "build", Path: "/data", Backend: "webdav", Identity: "one", RW: true}
	makeManager := func(s Spec) *manager {
		m := &manager{receipt: receipt{Session: Session{ID: s.id(), Spec: s}}}
		t.Cleanup(m.cleanup)
		return m
	}
	m := makeManager(s)
	if err := m.reserve(); err != nil {
		t.Fatal(err)
	}
	if err := m.record(); err != nil {
		t.Fatal(err)
	}
	if makeManager(s).reserve() == nil {
		t.Fatal("concurrent cache writer")
	}
	s.Hub = "team"
	other := makeManager(s)
	if err := other.reserve(); err != nil {
		t.Fatal(err)
	}
	s.Hub = "home"
	s.Identity = "changed"
	m.cleanup()
	if makeManager(s).reserve() == nil {
		t.Fatal("accepted changed identity")
	}
	if err := checkVFS(t.TempDir(), true); err == nil {
		t.Fatal("missing RC should not allow cleanup")
	}
}

// Explicit opt-in: this creates real local mounts over disposable data only.
func TestLocalRclone(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("LAZYLONGARM_TEST_LOCAL_MOUNT") != "1" {
		t.Skip("set LAZYLONGARM_TEST_LOCAL_MOUNT=1 on macOS with rclone")
	}
	for _, tc := range []struct {
		backend string
		rw      bool
	}{{"nfs", false}, {"webdav", false}, {"webdav", true}} {
		name := tc.backend
		if tc.rw {
			name += "-rw"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "sample"), []byte("sample"), 0600); err != nil {
				t.Fatal(err)
			}
			spec := Spec{Hub: "home", Path: dir, Worker: "demo", Identity: "local", Backend: tc.backend, RW: tc.rw}
			m := &manager{receipt: receipt{Session: Session{ID: spec.id(), Spec: spec}}}
			if err := m.reserve(); err != nil {
				t.Fatal(err)
			}
			defer m.cleanup()
			defer m.stopChild()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := m.start(ctx, []string{dir}); err != nil {
				t.Fatal(err)
			}
			if tc.backend == "nfs" {
				data, err := os.ReadFile(filepath.Join(m.Location, "sample"))
				if err != nil || string(data) != "sample" {
					t.Fatal("NFS read", err)
				}
				if err := os.WriteFile(filepath.Join(m.Location, "new"), []byte("bad"), 0600); err == nil {
					t.Fatal("NFS write succeeded")
				}
				// External unmount follows the same path as Finder Eject.
				if err := exec.CommandContext(ctx, "/sbin/umount", m.Location).Run(); err != nil {
					t.Fatal(err)
				}
				if gone, err := m.observe(); err != nil || !gone {
					t.Fatal("Eject was not detected", err)
				}
				if err := m.drain(); err != nil {
					t.Fatal(err)
				}
				if _, err := readReceipt(m.ID); !os.IsNotExist(err) {
					t.Fatal("stale Eject receipt", err)
				}
				return
			}
			check := func(method, file, body string, auth bool, want ...int) {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, method, m.Location+file, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				if auth {
					req.SetBasicAuth("finder", m.dav.password)
				}
				if method == "MOVE" {
					req.Header.Set("Destination", m.Location+"renamed")
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				io.Copy(io.Discard, resp.Body)
				for _, code := range want {
					if resp.StatusCode == code {
						return
					}
				}
				t.Fatalf("%s: %s", method, resp.Status)
			}
			check("GET", "sample", "", false, 401)
			check("GET", "sample", "", true, 200)
			check("PROPFIND", "", "", true, 207)
			if tc.rw {
				check("PUT", "new", "hello", true, 201)
				check("PUT", "new", "edited", true, 201, 204)
				check("MOVE", "new", "", true, 201, 204)
				check("DELETE", "sample", "", true, 204)
				check("PUT", "pending", "write", true, 201)
				if err := m.closeVolume(); err == nil {
					t.Fatal("closed with a pending write")
				}
				check("PUT", "bad", "x", true, 503)
				// Simulate a crash before write-back finishes. Reopen only this
				// disposable local remote with the same cache and verified identity.
				if err := m.child.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				<-m.exited
				m.cleanup()
				if sessions, err := List(); err != nil || len(sessions) != 1 || sessions[0].State != "recovery" {
					t.Fatalf("recovery state: %v %v", sessions, err)
				}
				m = &manager{receipt: receipt{Session: Session{ID: spec.id(), Spec: spec}}}
				if err := m.reserve(); err != nil {
					t.Fatal(err)
				}
				defer m.cleanup()
				defer m.stopChild()
				if err := m.start(ctx, []string{dir}); err != nil {
					t.Fatal(err)
				}
				for checkVFS(m.Runtime, true) != nil && ctx.Err() == nil {
					time.Sleep(100 * time.Millisecond)
				}
				for file, expected := range map[string]string{"renamed": "edited", "pending": "write"} {
					if got, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(got) != expected {
						t.Fatalf("%s missing or corrupt: %v", file, err)
					}
				}
			} else {
				check("PUT", "new", "bad", true, 403)
				if _, err := os.Stat(filepath.Join(dir, "new")); !os.IsNotExist(err) {
					t.Fatal("unexpected write")
				}
			}
			if err := m.closeVolume(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPrivateLoginFrame(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	spec := Spec{Worker: "demo", Hub: "team", Path: "/files", Backend: "webdav"}
	m := &manager{receipt: receipt{Session: Session{ID: spec.id(), Spec: spec, State: "waiting"}}}
	if err := m.reserve(); err != nil {
		t.Fatal(err)
	}
	defer m.cleanup()
	if err := m.record(); err != nil {
		t.Fatal(err)
	}
	m.dav = &gateway{password: "session-only-test"}
	defer func() { m.dav = nil }()
	for _, op := range []string{"status", "login"} {
		done := make(chan bool, 1)
		go func() {
			c, err := m.control.Accept()
			if err != nil {
				done <- false
				return
			}
			done <- !m.handle(c)
		}()
		resp, err := rpc(context.Background(), m.receipt, op)
		if err != nil {
			t.Fatal(err)
		}
		if !<-done {
			t.Fatal("controller stopped")
		}
		if (resp.password == m.dav.password) != (op == "login") {
			t.Fatal("unexpected login frame")
		}
		data, err := json.Marshal(resp)
		if err != nil || strings.Contains(string(data), m.dav.password) {
			t.Fatal("secret in JSON")
		}
	}
}
