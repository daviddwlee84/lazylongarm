package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/mount"
)

func TestFinderCLI(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("LAZYLONGARM_HUB", "")
	path := filepath.Join(root, "config.toml")
	const original = `[[hubs]]
id="team"
mode="public"
address="team.example.com:7443"
`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	const remote = "/reports/季度 1"
	const id = "123456abcdef1234"
	identity := "private-binding"
	var opens, prepared, revealed, closed int
	var openErr, revealErr error
	var session mount.Session
	ops := mountOps{
		prepare: func(c *config.Config, w, p, b string, rw bool) (mount.Spec, error) {
			prepared++
			return mount.Spec{Hub: c.ActiveHub, Worker: w, Path: p, Backend: b, RW: rw, Identity: identity, ConfigDir: "private-dir", Alias: "longarm-" + w}, nil
		},
		open: func(_ context.Context, s mount.Spec) (mount.Session, error) {
			opens++
			session = mount.Session{ID: id, State: "waiting", Spec: s, Location: "http://127.0.0.1:9876/"}
			return session, openErr
		},
		list: func() ([]mount.Session, error) { return []mount.Session{session}, nil },
		close: func(_ context.Context, got string) error {
			if got != id {
				t.Fatalf("close %s", got)
			}
			closed++
			return nil
		},
		reveal: func(context.Context, string) error { revealed++; return revealErr },
		login: func(context.Context, string) (string, string, error) {
			t.Fatal("never request a password in a pipe or JSON")
			return "", "", nil
		},
	}
	call := func(ok bool, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		code := execute(context.Background(), append([]string{"--config", path, "mount"}, args...), strings.NewReader(""), &out, &errOut, Dependencies{mounts: &ops})
		if (code == 0) != ok {
			t.Fatalf("%q code %d: %s / %s", args, code, out.String(), errOut.String())
		}
		if strings.Contains(out.String(), "private-") {
			t.Fatalf("internal fields exposed %s", out.String())
		}
		if strings.Contains(out.String(), "Checking the SSH route") || strings.Contains(errOut.String(), "\r") {
			t.Fatalf("unexpected redirected progress: %q / %q", out.String(), errOut.String())
		}
		if ok && strings.Contains(strings.Join(args, " "), "--json") && errOut.Len() != 0 {
			t.Fatalf("diagnostics in JSON mode: %q", errOut.String())
		}
		return out.String() + errOut.String()
	}
	call(false, "open", "worker-1", "--yes")
	call(false, "open", "worker-1", "--path", remote, "--rw", "--yes")
	call(false, "open", "worker-1", "--path", remote, "--backend", "other", "--yes")
	if prepared != 0 {
		t.Fatal("unexpected preflight on invalid input")
	}
	call(false, "open", "worker-1", "--path", remote)
	preview := call(true, "open", "worker-1", "--path", remote, "--save", "test", "--dry-run", "--json")
	if !json.Valid([]byte(preview)) || !strings.Contains(preview, "Loopback NFS") || opens != 0 || read() != original {
		t.Fatalf("preview %q", preview)
	}
	result := call(true, "open", "worker-1", "--path", remote, "--backend", "webdav", "--rw", "--no-open", "--save", "reports", "--json", "--yes")
	if opens != 1 || revealed != 0 || !session.Spec.RW || !json.Valid([]byte(result)) || !strings.Contains(result, "waiting") {
		t.Fatalf("open %q", result)
	}
	if cfg := read(); strings.Contains(cfg, "rw =") || !strings.Contains(cfg, "[[mounts]]") {
		t.Fatal("missing profile or persisted write access")
	}
	call(false, "open", "worker-1", "--path", remote, "--save", "reports", "--yes")
	call(false, "open", "--profile", "reports", "--path", "/different", "--yes")
	identity = "mismatch"
	call(false, "open", "--profile", "reports", "--yes")
	if opens != 1 {
		t.Fatal("started before validating the saved identity")
	}
	identity = "private-binding"
	if got := call(true, "open", "--profile", "reports", "--yes"); !strings.Contains(got, "Checking the SSH route...\nStarting the webdav mount...\n") {
		t.Fatalf("missing mount phases: %q", got)
	}
	if session.Spec.RW || session.Spec.Path != remote || session.Spec.Hub != "team" || session.Spec.Backend != "webdav" || revealed != 1 {
		t.Fatal("wrong profile or inherited write access")
	}
	revealErr = errors.New("Finder failed")
	if got := call(false, "open", "--profile", "reports", "--yes"); !strings.Contains(got, "mount close "+id) {
		t.Fatal(got)
	}
	openErr = errors.New("starting")
	if got := call(false, "open", "--profile", "reports", "--yes"); !strings.Contains(got, "mount close "+id) {
		t.Fatal(got)
	}
	// Simulate offline startup with no remaining client config.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	call(false, "login", id, "--json")
	call(false, "login", id)
	if got := call(true, "ls", "--json"); !json.Valid([]byte(got)) || !strings.Contains(got, id) {
		t.Fatal(got)
	}
	call(false, "close", id, "--hub", "other", "--yes")
	call(false, "close", id)
	call(true, "close", id, "--dry-run")
	if closed != 0 {
		t.Fatal("closed without confirmation")
	}
	call(true, "close", id, "--yes")
	if closed != 1 {
		t.Fatal("close not called")
	}
}

func TestFinderCompletions(t *testing.T) {
	values, d := complete(t, "mount", "open", "--backend", "")
	if strings.Join(values, ",") != "nfs,webdav" || d != ":4" {
		t.Fatalf("%v %q", values, d)
	}
	values, d = complete(t, "mount", "open", "")
	if strings.Join(values, ",") != "worker-1,gpu-2" || d != ":4" {
		t.Fatalf("%v %q", values, d)
	}
}

func TestSavedMountChoices(t *testing.T) {
	profiles := []config.Mount{{Hub: "first", Worker: "build", Name: "build_data"}, {Hub: "second", Worker: "build", Name: "other"}, {Hub: "first", Worker: "docs", Name: "docs"}}
	choices := mountChoices(profiles, "first", "build")
	if len(choices) != 2 || choices[0].Value != "new" || choices[1].Value != "profile:build_data" {
		t.Fatal(choices)
	}
}
