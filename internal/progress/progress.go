// Package progress renders one wait at a time on the CLI diagnostic stream.
package progress

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// Writer lets child output interrupt the spinner without erasing partial lines.
type Writer struct {
	out     io.Writer
	width   int
	mu      sync.Mutex
	drawn   int
	partial bool
}

func New(out io.Writer) *Writer {
	w := &Writer{out: out}
	if f, ok := out.(*os.File); ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
		width, _, err := term.GetSize(int(f.Fd()))
		if err == nil && width >= 24 {
			w.width = width - 1
		}
	}
	return w
}

func (w *Writer) clear() {
	if w.drawn > 0 {
		fmt.Fprint(w.out, "\r", strings.Repeat(" ", w.drawn), "\r")
		w.drawn = 0
	}
}

func (w *Writer) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clear()
	n, err := w.out.Write(b)
	if n > 0 {
		w.partial = b[n-1] != '\n'
	}
	return n, err
}

// Start is opt-in: ordinary writers (including JSON mode) receive no progress.
// Stop must run before prompts, error reporting, or the next phase.
func Start(ctx context.Context, out io.Writer, label string) func() {
	w, ok := out.(*Writer)
	if !ok {
		return func() {}
	}
	if w.width == 0 {
		fmt.Fprintln(w, label+"...")
		return func() {}
	}
	start := time.Now()
	frame := 0
	draw := func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.partial {
			return
		}
		spin := "|/-\\"
		line := fmt.Sprintf("%c %ds  %s", spin[frame%len(spin)], int(time.Since(start).Seconds()), label)
		if len(line) > w.width {
			line = line[:w.width-3] + "..."
		}
		fmt.Fprint(w.out, "\r", line)
		w.drawn = len(line)
		frame++
	}
	draw()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { w.mu.Lock(); w.clear(); w.mu.Unlock() }()
		ticker := time.NewTicker(125 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				draw()
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return sync.OnceFunc(func() { close(stop); <-done })
}
