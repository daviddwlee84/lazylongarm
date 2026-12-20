package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

// Explicit choices override the environment, including dashboard handoffs.
// A leaf flag named profile belongs to the mount command.
func selection(cmd *cobra.Command) (hub, profile string, err error) {
	for _, key := range []string{"hub", "profile", "client-profile"} {
		f := cmd.Flags().Lookup(key)
		if f == nil || !f.Changed || key == "profile" && f != cmd.Root().PersistentFlags().Lookup(key) {
			continue
		}
		if f.Value.String() == "" {
			return "", "", usage("--%s needs a %s id", key, key)
		}
		if hub != "" || profile != "" {
			return "", "", usage("choose only one of --hub, --profile or --client-profile")
		}
		if key == "hub" {
			hub = f.Value.String()
		} else {
			profile = f.Value.String()
		}
	}
	if hub == "" && profile == "" {
		profile = os.Getenv("LAZYLONGARM_PROFILE")
		if profile == "" {
			hub = os.Getenv("LAZYLONGARM_HUB")
		}
	}
	return
}

func completionSelection(cmd *cobra.Command, cfg *config.Config) bool {
	hub, profile, err := selection(cmd)
	if err != nil {
		return false
	}
	cfg.ActiveHub = hub
	if profile != "" {
		cfg.ActiveHub = cfg.ProfileID(profile)
		return cfg.ActiveHub != ""
	}
	return true
}
func (o *options) completeProfile(_ *cobra.Command, _ []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
	var pairs [][2]string
	if c := o.completionConfig(); c != nil {
		for _, h := range c.Hubs {
			pairs = append(pairs, [2]string{h.ProfileName(), h.Address})
		}
	}
	return candidates(nil, pairs), cobra.ShellCompDirectiveNoFileComp
}

type profileRow struct {
	Name string `json:"name,omitempty"`
	User string `json:"user,omitempty"`
	Role string `json:"role,omitempty"`
	clientRow
}

func discoverClients(root string) ([]profileRow, error) {
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		root = filepath.Join(home, ".config")
	}
	root, err := hubshare.ClientDir(root)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	rows := []profileRow{}
	for _, e := range entries {
		if !e.IsDir() || e.Name() != "longarm" && !strings.HasPrefix(e.Name(), "longarm-") {
			continue
		}
		dir := filepath.Join(root, e.Name())
		m, err := hubshare.LocalMembership(dir)
		if err != nil || !m.Joined() {
			continue
		}
		if _, err := hubshare.ClientKey(dir); err != nil {
			continue
		}
		rows = append(rows, profileRow{clientRow: clientRow{Address: m.Address, ConfigDir: dir}})
	}
	return rows, nil
}

func profileCommand(o *options) *cobra.Command {
	c := &cobra.Command{Use: "profile", Short: "Choose a local Longarm client by account and hub"}
	use := hubUseCommand(o)
	use.Use = "use NAME"
	use.Short = "Save the default client profile (use --profile for one invocation)"
	use.ValidArgsFunction = o.completeProfile
	var root string
	discover := &cobra.Command{Use: "discover", Short: "Find local longarm and longarm-* directories offline", Args: noArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		rows, err := discoverClients(root)
		if err != nil {
			return err
		}
		if o.json {
			return writeJSON(cmd.OutOrStdout(), rows)
		}
		for _, r := range rows {
			fmt.Fprintln(cmd.OutOrStdout(), r.ConfigDir, " ", r.Address)
		}
		if len(rows) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "No clients found. Sign in with longarm login first.")
		}
		return nil
	}}
	discover.Flags().StringVar(&root, "root", "", "parent directory (default ~/.config)")
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List profiles and last verified identities offline", Args: noArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := o.loadConfig(); err != nil {
			return err
		}
		cfg := o.cfg
		active := o.hubID
		if active == "" {
			active = cfg.DefaultID()
		}
		rows := []profileRow{}
		for _, h := range cfg.Hubs {
			dir, err := hubshare.CheckClient(cfg, h)
			r := profileRow{Name: h.ProfileName(), clientRow: clientRow{ID: h.ID, Address: h.Address, ConfigDir: dir, Active: active == h.ID, Default: cfg.DefaultID() == h.ID}}
			if h.Profile != nil {
				r.User, r.Role = h.Profile.User, h.Profile.Role
			}
			if err != nil {
				r.Problem = err.Error()
			}
			rows = append(rows, r)
		}
		if o.json {
			return writeJSON(cmd.OutOrStdout(), rows)
		}
		out := cmd.OutOrStdout()
		for _, r := range rows {
			label := r.Name
			if r.Active {
				label += " [active]"
			}
			if r.Default {
				label += " [default]"
			}
			identity := "unverified"
			if r.Role != "" {
				identity = r.User + " (" + r.Role + ")"
			}
			fmt.Fprintf(out, "%s  %s  %s\n  %s\n", label, identity, r.Address, r.ConfigDir)
			if r.Problem != "" {
				fmt.Fprintln(out, "  !", r.Problem)
			}
		}
		if len(rows) == 0 {
			fmt.Fprintln(out, "Run lazylongarm profile add to register a signed-in client.")
		}
		return nil
	}}
	c.AddCommand(list, discover, use, profileAddCommand(o))
	return c
}

func profileAddCommand(o *options) *cobra.Command {
	var dir string
	var yes bool
	c := &cobra.Command{Use: "add [NAME]", Aliases: []string{"import"}, Short: "Register an existing Longarm login after checking whoami", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := o.loadConfig(); err != nil {
			return err
		}
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		if name == "" || dir == "" {
			if !o.interactive(cmd) {
				return usage("provide NAME and --longarm-config-dir PATH")
			}
			if dir == "" && cmd.CalledAs() == "import" {
				rows, err := discoverClients("")
				if err != nil {
					return err
				}
				choices := []wizard.Choice{}
				for _, r := range rows {
					choices = append(choices, wizard.Choice{Value: r.ConfigDir, Label: filepath.Base(r.ConfigDir) + " · " + r.Address})
				}
				if len(choices) == 0 {
					return usage("no clients found in ~/.config; use profile add to enter a directory")
				}
				dir, err = wizard.Choose(cmd.Context(), "Import a signed-in client", choices, cmd.InOrStdin(), cmd.OutOrStdout())
				if err != nil {
					return err
				}
				if name == "" {
					name = strings.TrimPrefix(filepath.Base(dir), "longarm-")
					if name == "longarm" {
						name = ""
					}
				}
			}
			v, err := wizard.Edit(cmd.Context(), wizard.Spec{Title: "Add client profile", Description: "Check this login with longarm whoami. Credentials stay in place.", SubmitLabel: "Check identity", Fields: []wizard.Field{
				{Key: "name", Label: "Profile name", Required: true, Value: name, Help: "Lowercase letters, numbers and hyphens"},
				{Key: "dir", Label: "Longarm directory", Required: true, Value: dir, Help: "Directory containing hub.toml and tls/"},
			}}, cmd.InOrStdin(), cmd.OutOrStdout())
			if err != nil {
				return err
			}
			name, dir = strings.TrimSpace(v["name"]), strings.TrimSpace(v["dir"])
		}
		if strings.TrimSpace(dir) == "" {
			return usage("enter the signed-in Longarm directory")
		}
		if name == "" || config.Slug(name) != name {
			return usage("use a lowercase profile name with letters, digits and hyphens")
		}
		path, err := hubshare.ClientDir(dir)
		if err != nil {
			return err
		}
		m, err := hubshare.LocalMembership(path)
		if err != nil {
			return err
		}
		h, err := hubshare.DeriveHub(m, hubshare.Derive{ID: name, ConfigDir: path})
		if err != nil {
			return err
		}
		key, err := hubshare.ClientKey(path)
		if err != nil {
			return err
		}
		who, err := (&longarm.Client{ConfigDir: path}).WhoAmI(cmd.Context())
		if err != nil {
			return err
		}
		if who.Role != "admin" && who.Role != "client" {
			return usage("expected a client or admin login, got %q", who.Role)
		}
		if who.User == "" {
			who.User = who.Name
		}
		if who.User == "" {
			return usage("whoami returned no account")
		}
		h.Profile = &config.ClientProfile{Name: name, User: who.User, Role: who.Role, PublicKey: key}
		if err := prepareProfile(o.cfg, &h); err != nil {
			return err
		}
		detail := fmt.Sprintf("%s · %s (%s)\n%s\n%s\nLocal hub ID %s", name, who.User, who.Role, h.Address, path, h.ID)
		if err := o.reviewAccess(cmd, yes, "Save client profile?", detail); err != nil {
			return err
		}
		if err := o.cfg.Update(func(fresh *config.Config) error {
			if !reflect.DeepEqual(fresh.Hubs, o.cfg.Hubs) {
				return config.ErrConflict
			}
			// Pin any implicit legacy directory before adding another scope.
			for i := range fresh.Hubs {
				old := &fresh.Hubs[i]
				if old.ID != h.ID && old.ConfigDir == "" {
					path, err := hubshare.CheckClient(fresh, *old)
					if err != nil {
						return fmt.Errorf("verify existing client %s before adding a profile: %w", old.ID, err)
					}
					old.ConfigDir = path
				}
			}
			if _, err := hubshare.CheckClient(fresh, h); err != nil {
				return err
			}
			fresh.UpsertHub(h)
			return nil
		}); err != nil {
			return err
		}
		if o.json {
			return writeJSON(cmd.OutOrStdout(), map[string]string{"name": name, "id": h.ID, "user": who.User, "role": who.Role, "config_dir": path, "address": h.Address})
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Saved %s. Run lazylongarm --profile %s\n", detail, name)
		if o.dashboardStatus != nil {
			*o.dashboardStatus = "Saved " + name + " · press H to switch"
		}
		return nil
	}}
	c.Flags().StringVar(&dir, "longarm-config-dir", "", "signed-in client directory")
	c.Flags().BoolVar(&yes, "yes", false, "save without prompting")
	return c
}

// Adopt an existing scope only by directory. Two logins can have the
// same address and CA, yet must never inherit each other's SSH targets.
func prepareProfile(c *config.Config, h *config.Hub) error {
	for _, old := range c.Hubs {
		dir, err := hubshare.ClientDir(old.ConfigDir)
		if err != nil {
			return err
		}
		if dir != h.ConfigDir {
			continue
		}
		if err := (hubshare.Membership{Address: h.Address, CAFingerprint: h.CAFingerprint}).Matches(old); err != nil {
			return err
		}
		if old.Profile != nil && (old.Profile.Name != h.Profile.Name || old.Profile.User != h.Profile.User || old.Profile.Role != h.Profile.Role) {
			return usage("directory already belongs to %s (%s, %s)", old.Profile.Name, old.Profile.User, old.Profile.Role)
		}
		old.Profile, old.ConfigDir, old.CAFingerprint = h.Profile, h.ConfigDir, h.CAFingerprint
		*h = old
		break
	}
	for _, old := range c.Hubs {
		dir, err := hubshare.ClientDir(old.ConfigDir)
		if err != nil {
			return err
		}
		if dir != h.ConfigDir && (old.ID == h.ID || old.ID == h.ProfileName() || old.ProfileName() == h.ProfileName()) {
			return usage("profile name %q is already in use", h.ProfileName())
		}
	}
	_, err := hubshare.CheckClient(c, *h)
	return err
}
