package config

import (
	"path/filepath"
	"testing"
)

func TestSplitRemote(t *testing.T) {
	for _, tc := range []struct {
		in   string
		host string
		port int
		bad  bool
	}{
		{"3000", "", 3000, false},
		{"db.internal:5432", "db.internal", 5432, false},
		{"[::1]:8080", "::1", 8080, false},
		{":80", "", 0, true},
		{"0", "", 0, true},
		{"70000", "", 0, true},
		{"web", "", 0, true},
	} {
		h, p, err := SplitRemote(tc.in)
		if (err != nil) != tc.bad || h != tc.host || p != tc.port {
			t.Errorf("SplitRemote(%q) = %q %d %v", tc.in, h, p, err)
		}
	}
}

func TestForwardURLAndLocalPort(t *testing.T) {
	f := Forward{Name: "grafana", Worker: "worker-1", Remote: "3000"}
	if f.LocalPort() != 3000 || f.URL() != "http://127.0.0.1:3000/" {
		t.Fatal(f.LocalPort(), f.URL())
	}
	f.Local, f.Path = 13000, "login"
	if f.URL() != "http://127.0.0.1:13000/login" {
		t.Fatal(f.URL())
	}
}

func TestValidateForwards(t *testing.T) {
	base := func() *Config {
		return &Config{Forwards: []Forward{{Name: "grafana", Worker: "w1", Remote: "3000"}}}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Config){
		"duplicate name": func(c *Config) {
			c.Forwards = append(c.Forwards, Forward{Name: "grafana", Worker: "w2", Remote: "4000"})
		},
		"same local": func(c *Config) {
			c.Forwards = append(c.Forwards, Forward{Name: "other", Worker: "w2", Remote: "9", Local: 3000})
		},
		"bad name":    func(c *Config) { c.Forwards[0].Name = "Graf ana" },
		"no worker":   func(c *Config) { c.Forwards[0].Worker = "" },
		"bad remote":  func(c *Config) { c.Forwards[0].Remote = "x" },
		"unknown hub": func(c *Config) { c.Forwards[0].Hub = "nope" },
	} {
		c := base()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestForwardsRoundTripAndUpsert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	c, _ := Load(path, false)
	err := c.Update(func(c *Config) error {
		c.UpsertForward(Forward{Name: "web", Worker: "w1", Remote: "8080", CreatedAt: "2026-01-01T00:00:00Z"})
		c.UpsertForward(Forward{Name: "grafana", Worker: "w1", Remote: "3000"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path, true)
	if err != nil || len(loaded.Forwards) != 2 || loaded.Forwards[0].Name != "grafana" {
		t.Fatalf("%v %+v", err, loaded.Forwards)
	}
	loaded.UpsertForward(Forward{Name: "web", Worker: "w2", Remote: "8081"})
	if f, _ := loaded.ForwardByName("web"); f.Worker != "w2" || f.CreatedAt == "" {
		t.Fatalf("%+v", f)
	}
	if !loaded.RemoveForward("web") || loaded.RemoveForward("web") || len(loaded.Forwards) != 1 {
		t.Fatalf("%+v", loaded.Forwards)
	}
	if len(loaded.UnknownKeys()) != 0 {
		t.Fatal(loaded.UnknownKeys())
	}
}

func TestReplaceForward(t *testing.T) {
	c := &Config{}
	c.UpsertForward(Forward{Name: "b", Worker: "w", Remote: "1", CreatedAt: "t0"})
	c.UpsertForward(Forward{Name: "c", Worker: "w", Remote: "2"})
	if !c.ReplaceForward("b", Forward{Name: "z", Worker: "w", Remote: "3"}) {
		t.Fatal("not replaced")
	}
	if c.Forwards[0].Name != "c" || c.Forwards[1].Name != "z" || c.Forwards[1].CreatedAt != "t0" {
		t.Fatalf("%+v", c.Forwards)
	}
	if c.ReplaceForward("b", Forward{Name: "y"}) {
		t.Fatal("replaced a missing one")
	}
	c.ReplaceForward("z", Forward{Name: "c", Worker: "w", Remote: "3"})
	if err := c.Validate(); err == nil {
		t.Fatal("a rename onto an existing name passed validation")
	}
}

func TestCheckAndWriteRaw(t *testing.T) {
	path := t.TempDir() + "/config.toml"
	if _, err := Check([]byte("[[forwards]]\nname = \"Bad\"\n")); err == nil {
		t.Fatal("bad name passed")
	}
	unknown, err := Check([]byte("future = 1\n"))
	if err != nil || len(unknown) != 1 {
		t.Fatalf("unknown keys: %v %v", unknown, err)
	}
	if err := WriteRaw(path, nil, []byte("# hi\n")); err != nil {
		t.Fatal(err)
	}
	if err := WriteRaw(path, nil, []byte("# again\n")); err != ErrChangedOnDisk {
		t.Fatalf("expected conflict, got %v", err)
	}
	if err := WriteRaw(path, []byte("# hi\n"), []byte("# again\n")); err != nil {
		t.Fatal(err)
	}
}
