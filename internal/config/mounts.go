package config

import (
	"fmt"
	"path"
	"strings"
	"unicode"
)

// Mount is an opt-in Finder bookmark, never a running session. In particular,
// reopening a saved profile requires fresh consent for write access.
type Mount struct {
	Name     string `toml:"name" json:"name"`
	Hub      string `toml:"hub" json:"hub"`
	Worker   string `toml:"worker" json:"worker"`
	Path     string `toml:"remote" json:"remote"`
	Backend  string `toml:"backend" json:"backend"`
	Identity string `toml:"identity" json:"-"` // opaque local client binding, not a credential
}

func validateMounts(profiles []Mount, hubs map[string]bool) error {
	seen := map[string]bool{}
	for _, m := range profiles {
		switch {
		case m.Name == "" || Slug(m.Name) != m.Name:
			return fmt.Errorf("mount name %q must be a slug (lowercase letters, digits, dashes)", m.Name)
		case seen[m.Name]:
			return fmt.Errorf("mount names must be unique (%q)", m.Name)
		case !hubs[m.Hub]:
			return fmt.Errorf("mount %s references unknown hub %q", m.Name, m.Hub)
		case strings.TrimSpace(m.Worker) == "" || strings.IndexFunc(m.Worker, unicode.IsControl) >= 0:
			return fmt.Errorf("mount %s needs a worker", m.Name)
		case !path.IsAbs(m.Path) || path.Clean(m.Path) != m.Path || strings.Contains(m.Path, `\`) || strings.IndexFunc(m.Path, unicode.IsControl) >= 0:
			return fmt.Errorf("mount %s needs an absolute remote path", m.Name)
		case m.Backend != "nfs" && m.Backend != "webdav":
			return fmt.Errorf("mount %s needs backend nfs or webdav", m.Name)
		case m.Identity == "":
			return fmt.Errorf("mount %s lacks a client identity; recreate it with mount open --save", m.Name)
		}
		seen[m.Name] = true
	}
	return nil
}

func (c *Config) MountByName(name string) (Mount, bool) {
	for _, m := range c.Mounts {
		if m.Name == name {
			return m, true
		}
	}
	return Mount{}, false
}

// AddMount rejects even an identical name so an older Review cannot clobber
// another process's bookmark. Call it on the fresh config in Config.Update.
func (c *Config) AddMount(m Mount) error {
	if _, exists := c.MountByName(m.Name); exists {
		return fmt.Errorf("mount profile %q already exists; choose another name", m.Name)
	}
	h, ok := c.Hub(m.Hub)
	if !ok || m.Hub == "" {
		return fmt.Errorf("unknown mount hub %q", m.Hub)
	}
	if err := validateMounts([]Mount{m}, map[string]bool{h.ID: true}); err != nil {
		return err
	}
	c.Mounts = append(c.Mounts, m)
	return nil
}
