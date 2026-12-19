package config

import (
	"path/filepath"
	"testing"
)

func TestMountProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c, err := Load(path, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		c.UpsertHub(Hub{ID: id, Mode: ModePublic, Address: id + ".example.com:7443"})
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	stale, err := Load(path, true)
	if err != nil {
		t.Fatal(err)
	}
	a := Mount{Name: "reports", Hub: "first", Worker: "build", Path: "/data/reports", Backend: "nfs", Identity: "client-one"}
	b := Mount{Name: "reports", Hub: "second", Worker: "build", Path: "/data/reports", Backend: "webdav", Identity: "client-two"}
	if err := c.Update(func(c *Config) error { return c.AddMount(a) }); err != nil {
		t.Fatal(err)
	}
	if err := stale.Update(func(c *Config) error { return c.AddMount(b) }); err == nil {
		t.Fatal("concurrent name collision accepted")
	}
	b.Name = "team_reports"
	if err := stale.Update(func(c *Config) error { return c.AddMount(b) }); err != nil {
		t.Fatal(err)
	}
	got, ok := stale.MountByName(a.Name)
	if !ok || got != a {
		t.Fatal("changed the existing profile")
	}
	if err := stale.Update(func(c *Config) error { c.RemoveHub("first"); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(stale.Mounts) != 1 || stale.Mounts[0] != b {
		t.Fatal("wrong profile removed")
	}
	for name, edit := range map[string]func(*Mount){
		"unbound": func(m *Mount) { m.Hub = "" }, "unknown": func(m *Mount) { m.Hub = "third" },
		"missing path": func(m *Mount) { m.Path = "" }, "relative path": func(m *Mount) { m.Path = "home" },
		"missing identity": func(m *Mount) { m.Identity = "" }, "wrong backend": func(m *Mount) { m.Backend = "ftp" },
		"worker": func(m *Mount) { m.Worker = "" }, "bad name": func(m *Mount) { m.Name = "A B" },
	} {
		invalid := b
		edit(&invalid)
		sample := Config{Hubs: stale.Hubs, Mounts: []Mount{invalid}}
		if err := sample.Validate(); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
