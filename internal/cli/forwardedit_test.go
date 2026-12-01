package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestForwardEdit(t *testing.T) {
	fakeLongarm(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(freePort(t))
	if code, _, errOut := runFwd(t, cfg, "forward", "start", "w1", port, "--save", "svc"); code != 0 {
		t.Fatalf("start: %d %s", code, errOut)
	}
	ls := func() string {
		t.Helper()
		_, out, _ := runFwd(t, cfg, "--json", "forward", "ls")
		var rep struct {
			Forwards []struct {
				Name, State string
				Local       int
			}
		}
		if json.Unmarshal([]byte(out), &rep) != nil {
			t.Fatalf("ls: %s", out)
		}
		var s []string
		for _, f := range rep.Forwards {
			s = append(s, f.Name+"="+f.State+":"+strconv.Itoa(f.Local))
		}
		return strings.Join(s, " ")
	}

	// Non-TTY without flags asks for flags.
	if code, _, errOut := runFwd(t, cfg, "forward", "edit", "svc"); code != 2 || !strings.Contains(errOut, "--name") {
		t.Fatalf("no flags: %d %s", code, errOut)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "edit", "nope", "--name", "x"); code != 2 || !strings.Contains(errOut, "no saved forward") {
		t.Fatalf("unknown: %d %s", code, errOut)
	}
	if code, _, errOut := runFwd(t, cfg, "forward", "edit", "svc", "--name", "Bad Name"); code != 2 || !strings.Contains(errOut, "bad-name") {
		t.Fatalf("slug: %d %s", code, errOut)
	}

	// Rename: no restart, still up under the new name.
	code, out, errOut := runFwd(t, cfg, "--json", "forward", "edit", "svc", "--name", "metrics", "--path", "/login")
	var res forwardEditResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res.RenamedFrom != "svc" || res.Restarted || res.URL != "http://127.0.0.1:"+port+"/login" {
		t.Fatalf("rename: %d %s %s", code, out, errOut)
	}
	if got := ls(); got != "metrics=up:"+port {
		t.Fatalf("after rename: %s", got)
	}

	// New local port while up: the old one stops, the new one starts.
	port2 := strconv.Itoa(freePort(t))
	if code, _, errOut := runFwd(t, cfg, "forward", "edit", "metrics", "--local", port2); code != 0 || !strings.Contains(errOut, "restarted") {
		t.Fatalf("relocal: %d %s", code, errOut)
	}
	if got := ls(); got != "metrics=up:"+port2 {
		t.Fatalf("after relocal: %s", got)
	}

	// Offline worker: saved, but the old forward comes back.
	if code, _, errOut := runFwd(t, cfg, "forward", "edit", "metrics", "--worker", "w2"); code != 1 || !strings.Contains(errOut, "old forward runs again") {
		t.Fatalf("offline: %d %s", code, errOut)
	}
	// The profile now points at w2 while the old w1 forward holds its port.
	if got := ls(); got != "metrics=conflict:"+port2 {
		t.Fatalf("after failed restart: %s", got)
	}

	// --no-restart only saves.
	if code, _, errOut := runFwd(t, cfg, "forward", "edit", "metrics", "--worker", "w1", "--no-restart"); code != 0 {
		t.Fatalf("no-restart: %d %s", code, errOut)
	}
	if got := ls(); got != "metrics=up:"+port2 {
		t.Fatalf("after no-restart: %s", got)
	}
	if code, out, _ := runFwd(t, cfg, "forward", "edit", "metrics", "--worker", "w1"); code != 0 || !strings.Contains(out, "nothing to change") {
		t.Fatalf("no-op: %d %s", code, out)
	}
}

// fakeEditor sets $EDITOR to a script that runs body with the file as $1.
func fakeEditor(t *testing.T, body string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ed")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", p)
}

// runTTY is runFwd as if in a terminal, answering prompts from input.
func runTTY(t *testing.T, cfg, input string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	deps := Dependencies{Terminal: func(io.Reader, io.Writer) bool { return true }}
	code := execute(context.Background(), append([]string{"--config", cfg, "--color", "never"}, args...), strings.NewReader(input), &out, &errb, deps)
	return code, out.String(), errb.String()
}

func TestSettingsEdit(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.toml")
	orig := "# my notes\n[[forwards]]\nname = \"svc\"\nworker = \"w1\"\nremote = \"3000\"\n"
	if err := os.WriteFile(cfg, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	fakeEditor(t, `:`)
	if code, _, errOut := runTTY(t, cfg, "", "settings", "edit"); code != 0 || !strings.Contains(errOut, "No changes") {
		t.Fatalf("unchanged: %d %s", code, errOut)
	}

	// Valid edit: written verbatim, comments kept.
	fakeEditor(t, `sed 's/"svc"/"grafana"/' "$1" > "$1.x" && mv "$1.x" "$1"`)
	if code, _, errOut := runTTY(t, cfg, "", "settings", "edit"); code != 0 || !strings.Contains(errOut, "Saved") {
		t.Fatalf("valid: %d %s", code, errOut)
	}
	got, _ := os.ReadFile(cfg)
	if !strings.HasPrefix(string(got), "# my notes\n") || !strings.Contains(string(got), `name = "grafana"`) {
		t.Fatalf("written: %s", got)
	}

	// Without a terminal it refuses instead of starting an editor.
	if code, _, errOut := runFwd(t, cfg, "settings", "edit"); code != 2 || !strings.Contains(errOut, "needs a terminal") {
		t.Fatalf("non-TTY: %d %s", code, errOut)
	}

	// Invalid edit: offered again; declining writes nothing.
	fakeEditor(t, `echo 'remote = "nope"' >> "$1"`)
	code, _, errOut := runTTY(t, cfg, "n\n", "settings", "edit")
	if code == 0 || !strings.Contains(errOut, "Edit again?") || !strings.Contains(errOut, "not saved") {
		t.Fatalf("invalid: %d %s", code, errOut)
	}
	if after, _ := os.ReadFile(cfg); string(after) != string(got) {
		t.Fatalf("config changed by an invalid edit: %s", after)
	}

	// Another writer during the edit: refused, draft kept.
	fakeEditor(t, `echo '# mine' >> "$1"; echo '# theirs' >> "`+cfg+`"`)
	if code, _, errOut := runTTY(t, cfg, "", "settings", "edit"); code == 0 || !strings.Contains(errOut, "changed while you edited") {
		t.Fatalf("conflict: %d %s", code, errOut)
	}
}
