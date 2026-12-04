// Package hubjournal reads the Longarm Hub's systemd journal over SSH.
package hubjournal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/connection"
)

const DefaultLines = 200

// Check access separately because journalctl may return success and a partial
// view with a permission hint. Preserve other diagnostics and restrict sudo
// to journalctl itself.
const journalScript = `
export LC_ALL=C SYSTEMD_COLORS=0
diagnostic=$(journalctl --unit=longarm-hub.service --no-pager --lines=0 2>&1 >/dev/null)
status=$?
case "$diagnostic" in
  *"insufficient permissions"*|*"not seeing messages"*|*"Permission denied"*)
    exec sudo -n -- journalctl --unit=longarm-hub.service --no-pager --quiet --output=json --output-fields=MESSAGE,PRIORITY "$@"
    ;;
esac
if [ "$status" -ne 0 ]; then
  printf '%s\n' "$diagnostic" >&2
  exit "$status"
fi
exec journalctl --unit=longarm-hub.service --no-pager --quiet --output=json --output-fields=MESSAGE,PRIORITY "$@"
`

type Options struct {
	Lines  int
	Since  string
	Follow bool
}

type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

type Filter struct {
	level int
	match string
}

// NewFilter selects a minimum severity and a case-insensitive literal match.
func NewFilter(level, match string) (Filter, error) {
	rank := 0
	if level != "" {
		rank = severity(level)
		if rank == 0 {
			return Filter{}, fmt.Errorf("invalid level %q (use debug, info, warn, or error)", level)
		}
	}
	return Filter{level: rank, match: strings.ToLower(match)}, nil
}

func (f Filter) Matches(e Entry) bool {
	return severity(e.Level) >= f.level && strings.Contains(strings.ToLower(e.Message), f.match)
}

func severity(level string) int {
	switch strings.ToLower(level) {
	case "debug":
		return 1
	case "info":
		return 2
	case "warn", "warning":
		return 3
	case "err", "error":
		return 4
	}
	return 0
}

// Read calls emit in journal order. It returns when the snapshot ends, the
// stream disconnects, the callback fails, or the context is canceled.
func Read(ctx context.Context, host string, opts Options, emit func(Entry) error) error {
	if host == "" {
		return errors.New("Hub logs require a configured SSH host")
	}
	if opts.Lines < 0 || opts.Lines > 10000 {
		return errors.New("lines must be between 0 and 10000")
	}
	args := []string{"--lines=" + strconv.Itoa(opts.Lines)}
	if opts.Since != "" {
		args = append(args, "--since="+opts.Since)
	}
	if opts.Follow {
		args = append(args, "--follow")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := connection.Stream(ctx, host, journalScript, args, writer)
		_ = writer.Close()
		done <- err
	}()
	parseErr := readEntries(reader, emit)
	_ = reader.Close()
	if parseErr != nil {
		cancel()
	}
	err := <-done
	if parseErr != nil {
		return parseErr
	}
	if err != nil {
		var commandErr *connection.CommandError
		if errors.As(err, &commandErr) && strings.Contains(commandErr.Stderr, "sudo:") {
			return fmt.Errorf("cannot read the Hub journal over SSH (%w); use an SSH account with journal access or working non-interactive sudo", err)
		}
		return err
	}
	if opts.Follow {
		return errors.New("Hub journal stream ended")
	}
	return nil
}

func readEntries(r io.Reader, emit func(Entry) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		entry, err := parseEntry(scanner.Bytes())
		if err != nil {
			return fmt.Errorf("read Hub journal record: %w", err)
		}
		if err := emit(entry); err != nil {
			return err
		}
	}
	return scanner.Err()
}

var appLevel = regexp.MustCompile(`^time=[^ ]+ level=(DEBUG|INFO|WARN|ERROR) `)

func parseEntry(line []byte) (Entry, error) {
	var record struct {
		Timestamp string          `json:"__REALTIME_TIMESTAMP"`
		Priority  string          `json:"PRIORITY"`
		Message   json.RawMessage `json:"MESSAGE"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return Entry{}, err
	}
	micros, err := strconv.ParseInt(record.Timestamp, 10, 64)
	if err != nil {
		return Entry{}, fmt.Errorf("invalid journal timestamp: %w", err)
	}
	var message string
	if len(record.Message) == 0 || string(record.Message) == "null" || json.Unmarshal(record.Message, &message) != nil {
		message = "(message unavailable in journal)"
	}
	message = connection.Sanitize(message)
	message = strings.NewReplacer("\n", " ⏎ ", "\t", " ").Replace(message)
	level := "info"
	switch record.Priority {
	case "0", "1", "2", "3":
		level = "error"
	case "4":
		level = "warn"
	case "7":
		level = "debug"
	}
	if match := appLevel.FindStringSubmatchIndex(message); match != nil && strings.HasPrefix(message[match[1]:], "msg=") {
		level = strings.ToLower(message[match[2]:match[3]])
		message = message[match[1]:]
	}
	return Entry{Time: time.UnixMicro(micros).UTC(), Level: level, Message: message}, nil
}
