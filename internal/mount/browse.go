package mount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviddwlee84/lazylongarm/internal/config"
)

// Browser holds one immutable client and host key, not a mounted volume.
type Browser struct {
	spec           Spec
	runtime, hosts string
}

func NewBrowser(ctx context.Context, s Spec) (*Browser, error) {
	if err := Recheck(s); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("/tmp", "lla-browse-")
	if err != nil {
		return nil, err
	}
	b := &Browser{spec: s, runtime: dir}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b.hosts, err = sessionHosts(ctx, s, dir)
	if err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}
func (b *Browser) Close() {
	if b.hosts != "" {
		os.Remove(b.hosts)
	}
	os.Remove(b.runtime)
}

// Directories lists immediate children only, never the contents of files.
func (b *Browser) Directories(ctx context.Context, dir string) ([]string, error) {
	s := b.spec
	if !config.ValidMountPath(dir) || (dir != s.Path && !strings.HasPrefix(dir, strings.TrimSuffix(s.Path, "/")+"/")) {
		return nil, errors.New("choose a directory under the starting path")
	}
	s.Path = dir
	if err := Recheck(s); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var m manager
	m.Spec = s
	args := listingArgs()
	cmd := m.command(ctx, append(args, SFTPArgs(s, b.hosts)...)...)
	out := limitedOutput{remaining: 4 << 20}
	cmd.Stdout = &out
	err := runSFTP(ctx, cmd)
	if out.overflow {
		return nil, errors.New("directory listing too large; enter a more specific path")
	}
	if err != nil {
		return nil, err
	}
	return directoryNames(out.buf.Bytes())
}

// lsjson is a listing operation, not a VFS command (--read-only does not apply).
func listingArgs() []string {
	return []string{"lsjson", "--dirs-only", "--max-depth", "1", "--retries", "1", "--no-modtime", "--no-mimetype"}
}

func directoryNames(data []byte) ([]string, error) {
	var rows []struct {
		Name, Path string
		IsDir      bool
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &rows) != nil || rows == nil {
		return nil, errors.New("invalid directory listing from rclone")
	}
	var names []string
	for _, row := range rows {
		if !row.IsDir {
			continue
		}
		if row.Name == "" || row.Name != row.Path || path.Base(row.Name) != row.Name || !config.ValidMountPath("/"+row.Name) {
			return nil, errors.New("unsupported directory name; enter a path manually")
		}
		names = append(names, row.Name)
	}
	slices.Sort(names)
	return names, nil
}

type limitedOutput struct {
	buf       bytes.Buffer
	remaining int
	overflow  bool
}

func (o *limitedOutput) Write(p []byte) (int, error) {
	n := min(len(p), o.remaining)
	o.buf.Write(p[:n])
	o.remaining -= n
	if n < len(p) {
		o.overflow = true
	}
	return len(p), nil
}

// Keep diagnostics bounded and never echo raw paths, credentials or SSH output.
func runSFTP(ctx context.Context, cmd *exec.Cmd) error {
	diag := limitedOutput{remaining: 8192}
	cmd.Stderr = &diag
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("rclone is required; see mount doctor")
		}
		text := strings.ToLower(diag.buf.String())
		switch {
		case strings.Contains(text, "unknown flag"):
			return errors.New("unsupported rclone option; check the version with mount doctor")
		case strings.Contains(text, "host key"), strings.Contains(text, "identification has changed"):
			return errors.New("SSH host key verification failed; check this client's worker key")
		case strings.Contains(text, "permission denied"):
			return errors.New("SFTP permission denied; check access to the worker and directory")
		case strings.Contains(text, "not found"), strings.Contains(text, "not a directory"), strings.Contains(text, "no such file"):
			return errors.New("SFTP directory not found; check the remote path")
		default:
			return errors.New("SFTP connection failed; check worker availability, SSH host key and path (mount doctor)")
		}
	}
	return nil
}
