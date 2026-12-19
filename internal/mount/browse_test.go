package mount

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionHosts(t *testing.T) {
	dir := t.TempDir()
	runtime := t.TempDir()
	fixture, err := filepath.Abs("../longarm/testdata/upstream/info.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE", fixture)
	t.Setenv("EXPECTED", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("LONGARM_CONFIG_DIR", "wrong")
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("longarm", `#!/bin/sh
[ "$LONGARM_CONFIG_DIR" = "$EXPECTED" ] && [ "$*" = "info worker-1 --json" ] || exit 42
cat "$FIXTURE"
`)
	s := Spec{ConfigDir: dir, Worker: "worker-1"}
	ctx := t.Context()
	hosts, err := sessionHosts(ctx, s, runtime)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(hosts)
	if err != nil || !strings.HasPrefix(string(key), "longarm-worker-1 ssh-ed25519 ") {
		t.Fatal("missing temporary pin", err)
	}
	if st, err := os.Stat(hosts); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("unsafe key file")
	}
	if _, err := os.Stat(filepath.Join(dir, "known_hosts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("persistent trust changed")
	}
	write("longarm", `#!/bin/sh
printf '{"name":"wrong","sshHostKey":"invalid"}'`)
	if _, err := sessionHosts(ctx, s, runtime); err == nil || !strings.Contains(err.Error(), "requested worker") {
		t.Fatal(err)
	}
	write("known_hosts", string(key))
	if _, err := sessionHosts(ctx, s, runtime); err != nil {
		t.Fatal("pin should work offline", err)
	}
	for _, line := range []string{"@revoked " + string(key), "longarm-worker-1 invalid", string(key) + "longarm-worker-1 ssh-ed25519 conflicting", "longarm-worker-1 ssh-ed25519 invalid"} {
		write("known_hosts", line)
		if _, err := sessionHosts(ctx, s, runtime); err == nil || strings.Contains(err.Error(), "requested worker") {
			t.Fatal("invalid pin not rejected locally")
		}
	}
}

func TestDirectoryNames(t *testing.T) {
	names, err := directoryNames([]byte(`[{"Name":"測試 data","Path":"測試 data","IsDir":true},{"Name":"file"}]`))
	if err != nil || !slices.Equal(names, []string{"測試 data"}) {
		t.Fatal(names, err)
	}
	for _, name := range []string{"", "..", ".", "a/b", "/abs", "a\\b", "a\n", "\x1b[0m"} {
		data, _ := json.Marshal([]any{map[string]any{"Name": name, "Path": name, "IsDir": true}})
		if _, err := directoryNames(data); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	b := Browser{spec: Spec{Path: "/data"}}
	for _, dir := range []string{"/", "/datasets", "/data/../other"} {
		if _, err := b.Directories(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "starting path") {
			t.Fatal(dir, err)
		}
	}
}

func TestSFTPDiagnostics(t *testing.T) {
	ctx := t.Context()
	err := runSFTP(ctx, exec.CommandContext(ctx, "sh", "-c", "printf 'private: host key verification failed' >&2;exit 1"))
	if err == nil || !strings.Contains(err.Error(), "host key") || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(runSFTP(canceled, exec.CommandContext(canceled, "true")), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestWebDAVFinderArgs(t *testing.T) {
	s := Session{State: "waiting", Location: "http://127.0.0.1:12345/", Spec: Spec{Backend: "webdav"}}
	if args, err := finderArgs(s, nil); err != nil || !slices.Equal(args, []string{"-a", "Finder"}) {
		t.Fatal(args, err)
	}
	s.State = "mounted"
	if _, err := finderArgs(s, nil); err == nil {
		t.Fatal("unverified mount")
	}
	v := volume{kind: "webdav", path: "/Volumes/test", source: s.Location}
	if args, err := finderArgs(s, []volume{v}); err != nil || !slices.Equal(args, []string{v.path}) {
		t.Fatal(args, err)
	}
}

func TestLocalDirectoryListing(t *testing.T) {
	if os.Getenv("LAZYLONGARM_TEST_LOCAL_MOUNT") != "1" {
		t.Skip("requires local rclone")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "test folder", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	var m manager
	out, err := m.command(t.Context(), append(listingArgs(), dir)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := directoryNames(out)
	if err != nil || !slices.Equal(got, []string{"test folder"}) {
		t.Fatal(got, err)
	}
}
