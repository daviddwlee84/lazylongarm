package progress

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestPlainAndDisabled(t *testing.T) {
	var b bytes.Buffer
	Start(context.Background(), &b, "hidden")()
	w := New(&b)
	Start(context.Background(), w, "Waiting for mount")()
	if b.String() != "Waiting for mount...\n" {
		t.Fatalf("plain diagnostics: %q", b.String())
	}
}
func TestAnimatedOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b bytes.Buffer
		w := &Writer{out: &b, width: 32}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := Start(ctx, w, "Installing with Go")
		fmt.Fprint(w, "go: compiling ")
		time.Sleep(160 * time.Millisecond)
		fmt.Fprintln(w, "packages")
		cancel()
		stop()
		stop()
		if !strings.Contains(b.String(), "0s  Installing with Go") || !strings.HasSuffix(b.String(), "go: compiling packages\n") {
			t.Errorf("interleaved output: %q", b.String())
		}
	})
}
func TestSpinnerUpdatesAndClears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b bytes.Buffer
		w := &Writer{out: &b, width: 24}
		stop := Start(context.Background(), w, "Checking a very long release description")
		time.Sleep(300 * time.Millisecond)
		stop()
		if strings.Count(b.String(), "Checking") < 2 || !strings.HasSuffix(b.String(), strings.Repeat(" ", 24)+"\r") {
			t.Fatalf("frames: %q", b.String())
		}
	})
}
