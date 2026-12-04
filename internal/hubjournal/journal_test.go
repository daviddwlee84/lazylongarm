package hubjournal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/connection"
	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
)

func fakeJournalSSH(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses OpenSSH and POSIX shell fixtures")
	}
	dir := t.TempDir()
	files := map[string]string{
		"ssh": `#!/bin/sh
if [ "$1" = "-G" ]; then
  printf 'hostname hub.example.com\ncontrolmaster false\ncontrolpersist no\n'
  exit 0
fi
while [ "$1" != "--" ]; do shift; done
export FAKE_JOURNAL_HOST="$2"
[ "$FAKE_JOURNAL_MODE" != ssh-auth ] || { echo 'Permission denied (publickey).' >&2; exit 255; }
exec /bin/sh -c "$3"
`,
		"journalctl": `#!/bin/sh
if [ "$#" -eq 3 ]; then
  case "$FAKE_JOURNAL_MODE" in
    permission|no-sudo) echo 'No journal files were opened due to insufficient permissions.' >&2;;
    partial) echo 'Hint: You are currently not seeing messages from other users and the system.' >&2;;
    missing) echo 'journalctl unavailable' >&2; exit 127;;
  esac
  exit 0
fi
case " $* " in *" --output=json "*) ;; *) exit 3;; esac
if [ "$FAKE_JOURNAL_MODE" = permission ] || [ "$FAKE_JOURNAL_MODE" = partial ]; then
  [ "$FAKE_JOURNAL_SUDO" = yes ] || exit 42
fi
printf '{"__REALTIME_TIMESTAMP":"1796313600000000","PRIORITY":"6","MESSAGE":"time=now level=WARN msg=\\"node silent; marking offline\\" node=%s"}\n' "$FAKE_JOURNAL_HOST"
case " $* " in
  *" --follow "*) exec sleep 30;;
esac
`,
		"sudo": `#!/bin/sh
[ "$1" = "-n" ] && [ "$2" = "--" ] && [ "$3" = "journalctl" ] || exit 41
if [ "$FAKE_JOURNAL_MODE" = no-sudo ]; then
  echo 'sudo: a password is required' >&2
  exit 1
fi
export FAKE_JOURNAL_SUDO=yes
shift 2
exec "$@"
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestJournalOverSSH(t *testing.T) {
	fakeJournalSSH(t)
	for _, tc := range []struct{ mode, host, wantError string }{
		{"normal", "hub-one", ""},
		{"permission", "hub-two", ""},
		{"partial", "hub-two", ""},
		{"no-sudo", "hub-one", "journal access"},
		{"missing", "hub-one", "journalctl unavailable"},
		{"ssh-auth", "hub-one", "SSH authentication"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("FAKE_JOURNAL_MODE", tc.mode)
			var entries []Entry
			err := Read(t.Context(), tc.host, Options{Lines: 2, Since: "30 minutes ago"}, func(e Entry) error {
				entries = append(entries, e)
				return nil
			})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || len(entries) != 0 {
					t.Fatalf("Read returned %v and %v", entries, err)
				}
				if tc.mode == "ssh-auth" && !connection.IsAuthRequired(err) {
					t.Fatalf("lost SSH error type: %v", err)
				}
				return
			}
			if err != nil || len(entries) != 1 || entries[0].Level != "warn" || !strings.HasSuffix(entries[0].Message, "node="+tc.host) {
				t.Fatalf("Read returned %v and %v", entries, err)
			}
		})
	}
}

func TestCancelFollowAfterFirstEntry(t *testing.T) {
	fakeJournalSSH(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var received bool
	err := Read(ctx, "hub-one", Options{Lines: 1, Follow: true}, func(e Entry) error {
		received = true
		cancel()
		return nil
	})
	if !received || !errors.Is(err, context.Canceled) {
		t.Fatalf("received=%v, error=%v", received, err)
	}
}

func TestSeverityAndSafeRendering(t *testing.T) {
	entry, err := parseEntry([]byte(`{"__REALTIME_TIMESTAMP":"1796313600000000","PRIORITY":"6","MESSAGE":"time=now level=ERROR msg=\"relay: session down\" node=Worker-1\u001b]0;untrusted\u0007\nsecond"}`))
	if err != nil {
		t.Fatal(err)
	}
	filter, err := NewFilter("warn", "worker-1")
	if err != nil || !filter.Matches(entry) {
		t.Fatalf("filter missed %v: %v", entry, err)
	}
	plain := Render(entry, theme.New(false, true), time.TimeOnly)
	if !strings.Contains(plain, "ERROR [RELAY]") || !strings.Contains(plain, "⏎ second") || strings.ContainsAny(plain, "\x1b\n") || strings.Contains(plain, "untrusted") {
		t.Fatalf("plain render: %q", plain)
	}
	if colored := Render(entry, theme.New(true, true), time.TimeOnly); !strings.Contains(colored, "\x1b[") {
		t.Fatalf("no styles: %q", colored)
	}
	system, err := parseEntry([]byte(`{"__REALTIME_TIMESTAMP":"1796313600000001","PRIORITY":"4","MESSAGE":"service failed"}`))
	if err != nil || system.Level != "warn" {
		t.Fatalf("priority fallback: %v, %v", system, err)
	}
}
