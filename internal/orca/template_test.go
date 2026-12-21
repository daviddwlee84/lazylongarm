package orca

import (
	"context"
	"os"
	"testing"
)

// Opt-in integration test. Requires installed Desktop resources and nodejs.org.
func TestColdTemplate(t *testing.T) {
	if os.Getenv("TEST_ORCA_DESKTOP") != "1" {
		t.Skip("set TEST_ORCA_DESKTOP=1 to verify both Windows targets")
	}
	for _, arch := range []string{"arm64", "amd64"} {
		s, _ := fixture()
		s.Node.Arch = arch
		s.Artifacts = t.TempDir()
		b, e := s.packageWindows(context.Background())
		if e != nil {
			t.Fatal(arch, e)
		}
		if len(b) == 0 {
			t.Fatal("empty archive", arch)
		}
	}
}
