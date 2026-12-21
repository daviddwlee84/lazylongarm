package config

import (
	"fmt"
	"regexp"
)

// OrcaServer is a reference to a pairing saved by Orca. No pairing material
// belongs here. Adopted resources are not ours to terminate.
type OrcaServer struct {
	Hub         string `toml:"hub"`
	Worker      string `toml:"worker"`
	WorkerID    string `toml:"worker_id"`
	Session     string `toml:"session"`
	Name        string `toml:"name"`
	Port        int    `toml:"port"`
	Runtime     string `toml:"runtime"`
	Version     string `toml:"version,omitempty"`
	Environment string `toml:"environment,omitempty"`
	Adopted     bool   `toml:"adopted,omitempty"`
	Login       bool   `toml:"login,omitempty"`
}

var safeOrcaName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)

func (s OrcaServer) Validate() error {
	if !safeOrcaName.MatchString(s.Session) || !safeOrcaName.MatchString(s.Worker) || !safeOrcaName.MatchString(s.Name) || s.Port < 1024 || s.Port > 65535 {
		return fmt.Errorf("invalid Orca worker, session, name or port (use 1024..65535)")
	}
	switch s.Runtime {
	case "auto", "bundle", "system", "legacy":
	default:
		return fmt.Errorf("unknown Orca runtime %q", s.Runtime)
	}
	return nil
}
func validateOrca(servers []OrcaServer, hubs map[string]bool) error {
	seen := map[string]bool{}
	for _, s := range servers {
		if err := s.Validate(); err != nil {
			return err
		}
		if !hubs[s.Hub] || s.WorkerID == "" {
			return fmt.Errorf("Orca %s needs a registered profile and worker ID", s.Name)
		}
		for _, k := range []string{"name/" + s.Name, fmt.Sprint("port/", s.Port), s.Hub + "/" + s.Worker} {
			if seen[k] {
				return fmt.Errorf("duplicate Orca registration %s", k)
			}
			seen[k] = true
		}
	}
	return nil
}
