package config

import "testing"

func TestOrcaValidation(t *testing.T) {
	s := OrcaServer{Worker: "builder", Hub: "dev", WorkerID: "stable", Session: "orca-test", Port: 19000, Name: "Build", Runtime: "system"}
	hubs := map[string]bool{"dev": true}
	if err := validateOrca([]OrcaServer{s}, hubs); err != nil {
		t.Fatal(err)
	}
	if validateOrca([]OrcaServer{s, s}, hubs) == nil {
		t.Fatal("duplicate")
	}
	for _, bad := range []string{"../x", "x'", "x;exit", "-x", "a b"} {
		s.Session = bad
		if s.Validate() == nil {
			t.Fatal(bad)
		}
	}
}
