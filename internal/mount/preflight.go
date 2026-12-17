package mount

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
)

// Prepare checks local membership and OpenSSH's effective route, not reachability.
func Prepare(c *config.Config, worker, remote, backend string, rw bool) (Spec, error) {
	h, ok := c.Hub("")
	if !ok {
		return Spec{}, fmt.Errorf("select a configured client with --hub; see hub list")
	}
	dir, err := hubshare.CheckClient(c, *h)
	if err != nil {
		return Spec{}, fmt.Errorf("hub %s: %w", h.ID, err)
	}
	scope := ""
	if len(c.Hubs) > 1 {
		scope = h.ID
	}
	s := Spec{Hub: h.ID, Worker: worker, Path: remote, Backend: backend, RW: rw,
		Alias: companion.ScopedAlias(scope, worker), ConfigDir: dir}
	s.Identity, err = mountIdentity(s, h)
	if err != nil {
		return Spec{}, err
	}
	return s, nil
}

// Recheck binds a detached launch to the reviewed route, independently of
// changes to default_hub, shell overrides or the dashboard's current hub.
func Recheck(s Spec) error {
	id, err := mountIdentity(s, nil)
	if err != nil {
		return err
	}
	if id != s.Identity {
		return fmt.Errorf("mount client identity changed; review the hub and SSH alias again")
	}
	return nil
}

func checkSpec(s Spec) error {
	if err := companion.ValidWorkerName(s.Worker); err != nil {
		return err
	}
	if s.Hub == "" || (s.Alias != companion.LongarmAlias(s.Worker) &&
		(companion.ValidWorkerName(s.Hub) != nil || s.Alias != companion.ScopedAlias(s.Hub, s.Worker))) {
		return fmt.Errorf("invalid hub or worker alias for mount")
	}
	if !path.IsAbs(s.Path) || path.Clean(s.Path) != s.Path || !utf8.ValidString(s.Path) || strings.IndexFunc(s.Path, unicode.IsControl) >= 0 || strings.Contains(s.Path, `\`) {
		return fmt.Errorf("use an absolute POSIX directory without dot segments, backslashes or trailing separators")
	}
	switch s.Backend {
	case "nfs":
		if s.RW {
			return fmt.Errorf("NFS mounts are read-only; use --backend webdav for --rw")
		}
	case "webdav":
	default:
		return fmt.Errorf("mount backend must be nfs or webdav")
	}
	return nil
}

func mountIdentity(s Spec, expected *config.Hub) (string, error) {
	if err := checkSpec(s); err != nil {
		return "", err
	}
	bin, err := proxyBinary(s.ConfigDir)
	if err != nil {
		return "", err
	}
	member, err := hubshare.LocalMembership(s.ConfigDir)
	if err != nil {
		return "", err
	}
	if !member.Joined() {
		return "", fmt.Errorf("missing Longarm client membership for %s", s.Hub)
	}
	if expected != nil {
		if err := member.Matches(*expected); err != nil {
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := companion.System().MountRoute(ctx, s.Alias, s.Worker, s.ConfigDir, bin); err != nil {
		return "", err
	}
	parts := []string{s.Hub, member.Address, member.CAFingerprint, s.ConfigDir, s.Worker, s.Alias, bin}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00")))), nil
}

// These two paths appear as single-quoted words in an OpenSSH ProxyCommand,
// inside rclone's double-quoted SpaceSepList. Reject expansion or quoting syntax.
func proxyBinary(dir string) (string, error) {
	bin, err := longarm.Find()
	if err != nil {
		return "", err
	}
	for _, p := range []string{dir, bin} {
		if !filepath.IsAbs(p) || p != filepath.Clean(p) || strings.IndexFunc(p, unicode.IsControl) >= 0 || strings.ContainsAny(p, `"'\%$`) {
			return "", fmt.Errorf("mount requires plain absolute paths for longarm and config_dir")
		}
	}
	return bin, nil
}

// SFTPArgs uses an immutable copy of the checked route, not a second alias
// lookup on each reconnect. ProxyCommand is the only shell-interpreted option;
// the remote directory is always a separate rclone argument. Skip-links hides
// symlinks from listings, not a replacement for server-side access controls.
func SFTPArgs(s Spec) []string {
	bin, err := proxyBinary(s.ConfigDir)
	if err != nil || checkSpec(s) != nil {
		// Fail closed even if the binary vanished after Recheck.
		return []string{":sftp:/", "--sftp-ssh", "/usr/bin/false"}
	}
	cmd := strings.Join([]string{
		"ssh -F /dev/null -oBatchMode=yes -oConnectTimeout=10 -oClearAllForwardings=yes",
		"-oIdentityAgent=none -oIdentityFile=none -oStrictHostKeyChecking=yes -oUpdateHostKeys=no",
		"-oHostKeyAlias=" + companion.LongarmAlias(s.Worker),
		`"-oUserKnownHostsFile='` + filepath.Join(s.ConfigDir, "known_hosts") + `'"`,
		`"-oProxyCommand='` + bin + `' --config-dir '` + s.ConfigDir + `' proxy ` + s.Worker + `"`,
		"-l longarm " + s.Alias,
	}, " ")
	return []string{":sftp:" + s.Path, "--sftp-ssh", cmd, "--sftp-shell-type", "none", "--sftp-disable-hashcheck", "--sftp-skip-links"}
}

// Doctor is entirely local, even if a client has not been enrolled yet.
func Doctor() map[string]string {
	status := map[string]string{"platform": runtime.GOOS}
	if runtime.GOOS != "darwin" {
		status["platform"] += " (Finder mounts require macOS)"
	}
	for _, tool := range []string{"ssh", "rclone", "mount_nfs", "mount_webdav", "open", "umount"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			status[tool] = "missing; check installation and PATH"
			continue
		}
		status[tool] = p
	}
	if p, err := longarm.Find(); err == nil {
		status["longarm"] = p
	} else {
		status["longarm"] = "missing; install the Longarm client"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "rclone", "version").Output(); err == nil {
		status["rclone_version"], _, _ = strings.Cut(string(out), "\n")
	} else {
		status["rclone_version"] = "unavailable; check rclone version"
	}
	return status
}
