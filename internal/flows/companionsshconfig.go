package flows

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/companion"
	"github.com/daviddwlee84/lazylongarm/internal/plan"
)

// How the alias file reaches ssh (`--include`).
const (
	IncludeAuto = "auto" // edit ~/.ssh/config unless chezmoi manages it
	IncludeYes  = "yes"  // edit ~/.ssh/config
	IncludeNo   = "no"   // never edit it; print the line to add
)

// SSHConfigRequest asks for OpenSSH aliases (Host longarm-<worker>) that
// reach Workers through `longarm proxy`.
type SSHConfigRequest struct {
	Workers    []string
	HubID      string // set only for multiple hubs
	ConfigDir  string
	CheckOnly  bool
	File       string // the alias file lazylongarm owns
	UserConfig string // ~/.ssh/config
	Home       string // for the ~ form of the Include line
	Include    string // IncludeAuto | IncludeYes | IncludeNo
}

// SSHConfigState is read before planning.
type SSHConfigState struct {
	Resolves                  map[string]bool // worker → ssh -G already resolves its alias through longarm
	Stored                    map[string]bool
	Location                  companion.IncludeLocation
	CreateOnly, UnknownSource bool
	IncludePresent            bool // ~/.ssh/config already includes File (our block or the user's own line)
	ChezmoiManaged            bool // chezmoi manages ~/.ssh/config
}

// SSHConfigDeps runs the tools the steps need.
type SSHConfigDeps struct {
	Tools   companion.Tools                                           // ssh -G
	Longarm func(ctx context.Context, args ...string) ([]byte, error) // longarm with the hub's config dir
}

// ReadSSHConfigState checks what ssh resolves and what ~/.ssh/config has.
func ReadSSHConfigState(ctx context.Context, req SSHConfigRequest, tools companion.Tools) (SSHConfigState, error) {
	st := SSHConfigState{Resolves: map[string]bool{}, Stored: map[string]bool{}}
	if req.HubID != "" && companion.ValidWorkerName(req.HubID) != nil {
		return st, fmt.Errorf("invalid SSH hub id %q", req.HubID)
	}
	var old []byte
	if !req.CheckOnly {
		var err error
		old, err = os.ReadFile(req.File)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return st, err
		}
	}
	for _, w := range req.Workers {
		if err := companion.ValidWorkerName(w); err != nil {
			return st, err
		}
		ok, err := tools.AliasResolves(ctx, req.HubID, w, req.ConfigDir)
		if err != nil {
			return st, err
		}
		st.Resolves[w] = ok
		if !ok && !req.CheckOnly {
			st.Stored[w], err = companion.CheckStoredAlias(old, req.HubID, w, req.ConfigDir)
			if err != nil {
				return st, err
			}
		}
	}
	data, err := os.ReadFile(req.UserConfig)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return st, err
	}
	st.Location = companion.LocateInclude(data, req.File, req.Home)
	st.IncludePresent = st.Location.Global()
	if !req.CheckOnly && !st.IncludePresent {
		st.ChezmoiManaged, st.CreateOnly, st.UnknownSource = tools.ChezmoiSource(ctx, req.UserConfig)
	}
	return st, nil
}

// BuildCompanionSSHConfig plans the aliases for the workers ssh does not
// resolve through longarm yet.
func BuildCompanionSSHConfig(req SSHConfigRequest, st SSHConfigState, deps SSHConfigDeps) (*plan.Plan, error) {
	if len(req.Workers) == 0 {
		return nil, fmt.Errorf("no workers selected")
	}
	p := &plan.Plan{Kind: "companion-ssh-config", Key: "local", Title: "Longarm ssh aliases (Host longarm-<worker>)"}
	if err := addSSHConfigSteps(p, req, st, deps); err != nil {
		return nil, err
	}
	return p, nil
}

// addSSHConfigSteps adds the alias steps (shared with `companion remotes
// --transport longarm`): write the alias file, include it from
// ~/.ssh/config, and check that ssh resolves each alias through longarm.
func addSSHConfigSteps(p *plan.Plan, req SSHConfigRequest, st SSHConfigState, deps SSHConfigDeps) error {
	switch req.Include {
	case "":
		req.Include = IncludeAuto
	case IncludeAuto, IncludeYes, IncludeNo:
	default:
		return fmt.Errorf("--include must be auto, yes or no, not %q", req.Include)
	}
	var missing, aliases, generate []string
	for _, w := range req.Workers {
		if err := companion.ValidWorkerName(w); err != nil {
			return err
		}
		aliases = append(aliases, companion.ScopedAlias(req.HubID, w))
		if !st.Resolves[w] {
			missing = append(missing, w)
			if !st.Stored[w] {
				generate = append(generate, w)
			}
		}
	}
	line := companion.IncludeLine(req.File, req.Home)
	p.Summary = append(p.Summary, [2]string{"aliases", strings.Join(aliases, ", ")})
	if len(missing) == 0 {
		p.Summary = append(p.Summary, [2]string{"ssh", "already reaches them through longarm"})
		return nil
	}
	p.Summary = append(p.Summary, [2]string{"alias file", req.File})
	missingAliases := make([]string, len(missing))
	for i, w := range missing {
		missingAliases[i] = companion.ScopedAlias(req.HubID, w)
	}

	if len(generate) > 0 && !req.CheckOnly {
		p.Steps = append(p.Steps, plan.Step{
			ID:         "ssh-aliases",
			Title:      "Write Longarm ssh aliases to " + req.File,
			Idempotent: true,
			Actions: []plan.Action{{Where: "local", Display: "longarm ssh-config " + strings.Join(generate, " ") + "  → merged into " + req.File +
				"\n(also records the workers' sshd host keys, fetched over mTLS, in Longarm's known_hosts)"}},
			Apply: func(ctx context.Context, env *plan.Env) error {
				out, err := deps.Longarm(ctx, append([]string{"ssh-config"}, generate...)...)
				if err != nil {
					return err
				}
				out, err = companion.ScopeAliases(out, req.HubID, req.ConfigDir)
				if err != nil {
					return err
				}
				got := map[string]bool{}
				for _, h := range companion.AliasHosts(out) {
					got[h] = true
				}
				if len(got) != len(generate) {
					return fmt.Errorf("unexpected alias count from longarm ssh-config")
				}
				for _, w := range generate {
					a := companion.ScopedAlias(req.HubID, w)
					if !got[a] {
						return fmt.Errorf("longarm ssh-config printed no entry for %s", a)
					}
				}
				old, err := os.ReadFile(req.File)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				for _, w := range generate {
					if _, err := companion.CheckStoredAlias(old, req.HubID, w, req.ConfigDir); err != nil {
						return err
					}
				}
				return companion.WriteFileAtomic(req.File, companion.MergeAliases(old, out), 0o600, 0o700)
			},
		})
	}
	hint := fmt.Sprintf("place `%s` at the top of %s before any Host or Match; or rerun with --include yes", line, req.UserConfig)
	loc := st.Location
	if loc.Uncertain {
		hint = fmt.Sprintf("check the Include at %s:%d; %s", req.UserConfig, loc.Line, hint)
	} else if loc.Block != "" {
		hint = fmt.Sprintf("Include at %s:%d is inside %s (line %d); %s", req.UserConfig, loc.Line, loc.Block, loc.BlockLine, hint)
	}
	inject := !st.IncludePresent && !req.CheckOnly
	switch {
	case st.IncludePresent:
		p.Summary = append(p.Summary, [2]string{"~/.ssh/config", "already includes the alias file"})
	case req.Include == IncludeNo:
		inject = false
		hint = "--include no: " + hint
	case req.Include == IncludeAuto:
		switch {
		case st.UnknownSource:
			inject = false
			hint = "could not confirm chezmoi ownership; " + hint
		case st.CreateOnly:
			inject = false
			hint = "chezmoi only seeds this file; " + hint
		case st.ChezmoiManaged:
			inject = false
			hint = "chezmoi manages this file: edit its source and apply; " + hint
		case loc.Line != 0:
			inject = false
		}
	}
	if !st.IncludePresent && (!inject || loc.Line != 0) {
		p.Warnings = append(p.Warnings, hint)
	}
	if inject {
		undo := "lazylongarm companion ssh-config --remove"
		if req.HubID != "" {
			undo += " --all-hubs"
		}
		p.Summary = append(p.Summary, [2]string{"~/.ssh/config", "gets a marked Include block at the top (remove entire alias file: " + undo + ")"})
		p.Steps = append(p.Steps, plan.Step{
			ID:         "ssh-include",
			Title:      "Include the alias file from " + req.UserConfig,
			Idempotent: true,
			Actions: []plan.Action{{Where: "local", Display: "add at the top of " + req.UserConfig + " (backup: " + backupPath(req.UserConfig) + "):\n" +
				companion.IncludeBegin + "\n" + line + "\n" + companion.IncludeEnd}},
			Check: func(ctx context.Context, env *plan.Env) (bool, error) {
				data, err := os.ReadFile(req.UserConfig)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return false, err
				}
				return companion.HasInclude(data, req.File, req.Home), nil
			},
			Apply: func(ctx context.Context, env *plan.Env) error {
				return editUserConfig(req.UserConfig, func(b []byte) ([]byte, bool) { return companion.InjectInclude(b, line) })
			},
		})
	}

	p.Steps = append(p.Steps, plan.Step{
		ID:       "ssh-resolve",
		Title:    "Check that ssh reaches " + strings.Join(missingAliases, ", ") + " through longarm",
		ReadOnly: true,
		Actions:  []plan.Action{{Where: "local", Display: "ssh -G <alias>: ProxyCommand longarm … proxy <worker>"}},
		Apply: func(ctx context.Context, env *plan.Env) error {
			for _, w := range missing {
				ok := st.Resolves[w]
				if !req.CheckOnly {
					var err error
					ok, err = deps.Tools.AliasResolves(ctx, req.HubID, w, req.ConfigDir)
					if err != nil {
						return err
					}
				}
				if !ok {
					alias := companion.ScopedAlias(req.HubID, w)
					if !st.IncludePresent && !inject {
						check := "lazylongarm companion ssh-config --check "
						if req.HubID != "" {
							check += "--hub " + req.HubID + " "
						}
						return plan.WithFix(fmt.Errorf("%w for %s", plan.ErrPendingManual, alias), hint+". Verify: "+check+strings.Join(req.Workers, " "))
					}
					return plan.WithFix(fmt.Errorf("ssh does not resolve %s through longarm", alias), "inspect ssh -G "+alias+" and conflicting SSH rules")
				}
			}
			return nil
		},
	})
	return nil
}

// BuildCompanionSSHConfigRemove plans undoing BuildCompanionSSHConfig: the
// marked block in ~/.ssh/config and the alias file. An Include line the
// user wrote themselves stays.
func BuildCompanionSSHConfigRemove(req SSHConfigRequest) *plan.Plan {
	p := &plan.Plan{Kind: "companion-ssh-config-remove", Key: "local", Title: "Remove ALL Longarm ssh aliases in this file (all hubs)"}
	rootEdit := "the marked lazylongarm block only; the rest is left as it is"
	if req.Include == IncludeNo {
		rootEdit = "unchanged (--include no)"
	}
	p.Summary = append(p.Summary, [2]string{"alias file", req.File}, [2]string{"~/.ssh/config", rootEdit})
	p.Warnings = append(p.Warnings, "hc/herdr machines registered as longarm-<worker> stop connecting; remove them there (hc machine rm, herdr machine remove)")
	hasBlock := func() (bool, error) {
		data, err := os.ReadFile(req.UserConfig)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		_, found := companion.RemoveInclude(data)
		return found, err
	}
	p.Steps = append(p.Steps,
		plan.Step{
			ID:         "ssh-include-remove",
			Title:      "Remove the lazylongarm Include block from " + req.UserConfig,
			Idempotent: true,
			Actions:    []plan.Action{{Where: "local", Display: "delete the lines between the lazylongarm markers (backup: " + backupPath(req.UserConfig) + ")"}},
			Check: func(ctx context.Context, env *plan.Env) (bool, error) {
				found, err := hasBlock()
				return !found, err
			},
			Apply: func(ctx context.Context, env *plan.Env) error {
				return editUserConfig(req.UserConfig, companion.RemoveInclude)
			},
		},
		plan.Step{
			ID:         "ssh-aliases-remove",
			Title:      "Delete " + req.File,
			Idempotent: true,
			Actions:    []plan.Action{{Where: "local", Display: "rm " + req.File}},
			Check: func(ctx context.Context, env *plan.Env) (bool, error) {
				_, err := os.Stat(req.File)
				return errors.Is(err, os.ErrNotExist), nil
			},
			Apply: func(ctx context.Context, env *plan.Env) error {
				if err := os.Remove(req.File); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				_ = os.Remove(filepath.Dir(req.File)) // only when empty
				return nil
			},
		})
	if req.Include == IncludeNo {
		p.Steps = p.Steps[1:]
	}
	return p
}

func backupPath(path string) string { return path + ".lazylongarm.bak" }

// editUserConfig rewrites ~/.ssh/config through edit, keeping a backup of
// the previous content. A missing file is treated as empty.
func editUserConfig(path string, edit func([]byte) ([]byte, bool)) error {
	data, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, changed := edit(data)
	if !changed {
		return nil
	}
	if exists {
		if err := companion.WriteFileAtomic(backupPath(path), data, 0o600, 0o700); err != nil {
			return fmt.Errorf("back up %s: %w", path, err)
		}
	}
	return companion.WriteFileAtomic(path, out, 0o600, 0o700)
}
