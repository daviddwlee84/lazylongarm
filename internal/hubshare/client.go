package hubshare

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/config"
)

// ClientDir resolves a local directory once, before starting any subprocess.
func ClientDir(dir string) (string, error) {
	dir, err := LongarmDir(dir)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, dir[2:])
	}
	return filepath.Abs(dir)
}

// CheckClient checks local metadata only. This is not proof of live login.
func CheckClient(c *config.Config, h config.Hub) (string, error) {
	dir, err := ClientDir(h.ConfigDir)
	if err != nil {
		return "", err
	}
	info, _ := os.Stat(dir)
	for _, other := range c.Hubs {
		if other.ID == h.ID {
			continue
		}
		path, err := ClientDir(other.ConfigDir)
		if err != nil {
			return dir, err
		}
		otherInfo, _ := os.Stat(path)
		if path == dir || (info != nil && otherInfo != nil && os.SameFile(info, otherInfo)) {
			return dir, fmt.Errorf("shares a client directory with %q; set a separate config_dir for each hub", other.ID)
		}
	}
	m, err := LocalMembership(dir)
	if err != nil {
		return dir, err
	}
	return dir, m.Matches(h)
}

// SelectClient sets only the effective in-memory view. Keep bootstrap and
// single-hub workflows usable before a client has been enrolled.
func SelectClient(c *config.Config, id string) error {
	h, ok := c.Hub(id)
	if !ok {
		if id == "" && c.ActiveHub == "" && len(c.Hubs) == 0 {
			return nil
		}
		return fmt.Errorf("no hub %q; see `lazylongarm hub list`", id)
	}
	if len(c.Hubs) > 1 {
		dir, err := CheckClient(c, *h)
		if err != nil {
			return fmt.Errorf("hub %q (%s): %w; check `lazylongarm hub list` and config_dir", h.ID, dir, err)
		}
		h.ConfigDir = dir
	}
	c.ActiveHub = h.ID
	return nil
}
