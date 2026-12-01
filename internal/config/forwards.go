package config

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Forward is a named port forward kept for a long-lived service on a worker
// (`lazylongarm forward start … --save NAME`, `forward up`). Ad-hoc forwards
// are never written here; they live only in the Longarm daemon.
type Forward struct {
	Name   string `toml:"name"`
	Worker string `toml:"worker"`
	// Remote is [host:]port as seen from the worker; empty host = its 127.0.0.1.
	Remote string `toml:"remote"`
	// Local is the port on this machine's 127.0.0.1; 0 = the remote port.
	Local int `toml:"local,omitempty"`
	// Path is appended to the URL that `forward open` and the dashboard open.
	Path string `toml:"path,omitempty"`
	// Hub selects the Longarm client config dir; empty = the default hub.
	Hub       string `toml:"hub,omitempty"`
	CreatedAt string `toml:"created_at,omitempty"`
}

// SplitRemote parses "[host:]port" into its parts (host "" when absent).
func SplitRemote(remote string) (host string, port int, err error) {
	p := remote
	if i := strings.LastIndex(remote, ":"); i >= 0 {
		host, p = remote[:i], remote[i+1:]
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		if host == "" {
			return "", 0, fmt.Errorf("remote %q: empty host before ':'", remote)
		}
	}
	port, err = strconv.Atoi(p)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("remote %q: port must be 1-65535", remote)
	}
	return host, port, nil
}

// LocalPort is the port this forward listens on locally.
func (f Forward) LocalPort() int {
	if f.Local > 0 {
		return f.Local
	}
	_, p, err := SplitRemote(f.Remote)
	if err != nil {
		return 0
	}
	return p
}

// URL is where the forwarded service is reached from this machine.
func (f Forward) URL() string {
	path := f.Path
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if path == "" {
		path = "/"
	}
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(f.LocalPort())) + path
}

func (f Forward) validate() error {
	if f.Name == "" || Slug(f.Name) != f.Name {
		return fmt.Errorf("forward name %q must be a slug (lowercase letters, digits, dashes)", f.Name)
	}
	if f.Worker == "" {
		return fmt.Errorf("forward %s: worker is required", f.Name)
	}
	if _, _, err := SplitRemote(f.Remote); err != nil {
		return fmt.Errorf("forward %s: %w", f.Name, err)
	}
	if f.Local < 0 || f.Local > 65535 {
		return fmt.Errorf("forward %s: local port must be 1-65535 (0 = same as remote)", f.Name)
	}
	return nil
}

func validateForwards(fs []Forward, hubs map[string]bool) error {
	names, ports := map[string]bool{}, map[int]string{}
	for _, f := range fs {
		if err := f.validate(); err != nil {
			return err
		}
		if names[f.Name] {
			return fmt.Errorf("forward names must be unique (%q)", f.Name)
		}
		names[f.Name] = true
		if other, ok := ports[f.LocalPort()]; ok {
			return fmt.Errorf("forwards %s and %s both use local port %d", other, f.Name, f.LocalPort())
		}
		ports[f.LocalPort()] = f.Name
		if f.Hub != "" && !hubs[f.Hub] {
			return fmt.Errorf("forward %s references unknown hub %q", f.Name, f.Hub)
		}
	}
	return nil
}

// ForwardByName returns the profile named name.
func (c *Config) ForwardByName(name string) (*Forward, bool) {
	for i := range c.Forwards {
		if c.Forwards[i].Name == name {
			return &c.Forwards[i], true
		}
	}
	return nil, false
}

// UpsertForward inserts or replaces f by name, keeping created_at.
func (c *Config) UpsertForward(f Forward) {
	for i := range c.Forwards {
		if c.Forwards[i].Name == f.Name {
			if f.CreatedAt == "" {
				f.CreatedAt = c.Forwards[i].CreatedAt
			}
			c.Forwards[i] = f
			return
		}
	}
	c.Forwards = append(c.Forwards, f)
	sort.SliceStable(c.Forwards, func(a, b int) bool { return c.Forwards[a].Name < c.Forwards[b].Name })
}

// RemoveForward deletes the profile named name; it reports whether one existed.
func (c *Config) RemoveForward(name string) bool {
	out := c.Forwards[:0]
	found := false
	for _, f := range c.Forwards {
		if f.Name == name {
			found = true
			continue
		}
		out = append(out, f)
	}
	c.Forwards = out
	return found
}

// ReplaceForward replaces the profile named old with f (which may carry a
// new name), keeping created_at; it reports whether old existed.
func (c *Config) ReplaceForward(old string, f Forward) bool {
	for i := range c.Forwards {
		if c.Forwards[i].Name == old {
			if f.CreatedAt == "" {
				f.CreatedAt = c.Forwards[i].CreatedAt
			}
			c.Forwards[i] = f
			sort.SliceStable(c.Forwards, func(a, b int) bool { return c.Forwards[a].Name < c.Forwards[b].Name })
			return true
		}
	}
	return false
}
