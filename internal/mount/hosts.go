package mount

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

// Longarm records literal host aliases. Never treat a pattern, hashed name,
// marker or unreadable entry as proof that there is no existing pin.
func pinnedKey(dir, alias string) (string, error) {
	name := filepath.Join(dir, "known_hosts")
	st, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("cannot verify the Longarm known_hosts file")
	}
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var key string
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 3 || companion.ValidWorkerName(parts[0]) != nil || strings.IndexFunc(line, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) >= 0 {
			return "", errors.New("unsupported or marked entry in Longarm known_hosts; verify host keys before connecting")
		}
		if !strings.EqualFold(parts[0], alias) {
			continue
		}
		entry := parts[1] + " " + parts[2]
		if key != "" && entry != key {
			return "", errors.New("conflicting Longarm SSH host keys; verify the worker identity")
		}
		key = entry
	}
	return key, lines.Err()
}

// Freeze a single worker key for reconnects. An SSH failure never triggers a
// lookup or replacement. The caller owns and cleans the private runtime.
func sessionHosts(ctx context.Context, s Spec, runtime string) (string, error) {
	alias := companion.LongarmAlias(s.Worker)
	key, err := pinnedKey(s.ConfigDir, alias)
	if err != nil {
		return "", err
	}
	if key == "" {
		bin, err := proxyBinary(s.ConfigDir)
		if err != nil {
			return "", err
		}
		client := longarm.Client{Bin: bin, ConfigDir: s.ConfigDir}
		key, err = client.WorkerHostKey(ctx, s.Worker)
		if err != nil {
			return "", err
		}
	}
	fields := strings.Fields(key)
	if len(fields) != 2 || strings.IndexFunc(key, unicode.IsControl) >= 0 || key != strings.Join(fields, " ") {
		return "", errors.New("expected one Longarm SSH public host key")
	}
	check := exec.CommandContext(ctx, "ssh-keygen", "-l", "-f", "-")
	check.Stdin = strings.NewReader(key + "\n")
	if err := check.Run(); err != nil {
		return "", fmt.Errorf("cannot validate worker SSH host key; verify the key and ssh-keygen installation: %w", err)
	}
	name := filepath.Join(runtime, "known_hosts")
	if err := os.WriteFile(name, []byte(alias+" "+key+"\n"), 0600); err != nil {
		return "", err
	}
	return name, nil
}
