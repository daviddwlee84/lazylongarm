// Package config owns lazylongarm's preferences and registrations: hubs it
// set up or joined and the machines (targets) it manages. Longarm's own
// state stays in Longarm's directories; this file only references it.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

// ErrConflict means the file changed on disk after it was loaded. Only Save
// (a whole-document write) returns it; Update merges instead.
var ErrConflict = errors.New("config file changed since it was loaded; reload and retry")

// Hub modes.
const (
	ModePublic   = "public"   // hub has a public DNS name / IP; nodes dial <fqdn>:7443
	ModePrivate  = "private"  // hub reachable only on the user's private network (e.g. a tailnet IP)
	ModeExisting = "existing" // joined a hub someone else operates
)

// Config is the whole file.
type Config struct {
	ActiveHub  string     `toml:"-" json:"-"` // runtime selection; never change the saved default implicitly
	DefaultHub string     `toml:"default_hub,omitempty"`
	Hubs       []Hub      `toml:"hubs,omitempty"`
	Targets    []Target   `toml:"targets,omitempty"`
	TUI        TUI        `toml:"tui,omitempty"`
	Companions Companions `toml:"companions,omitempty"`
	Forwards   []Forward  `toml:"forwards,omitempty"`
	Mounts     []Mount    `toml:"mounts,omitempty"`

	path    string
	digest  string
	unknown []unknownKey // keys this build does not know; kept on write
}

// ClientProfile is local metadata captured at registration. The hub ID
// remains the stable scope for existing targets, forwards and mounts.
type ClientProfile struct {
	Name      string `toml:"name"`
	User      string `toml:"user"`
	Role      string `toml:"role"`
	PublicKey string `toml:"public_key_sha256"`
}

func (h Hub) ProfileName() string {
	if h.Profile != nil {
		return h.Profile.Name
	}
	return h.ID
}

func (c *Config) ProfileID(name string) string {
	for _, h := range c.Hubs {
		if h.ProfileName() == name {
			return h.ID
		}
	}
	return ""
}

// Hub is a longarm-hub this machine is (or will be) enrolled with.
type Hub struct {
	Profile       *ClientProfile `toml:"profile,omitempty" json:"-"`
	ID            string         `toml:"id"`
	Name          string         `toml:"name,omitempty"`
	Mode          string         `toml:"mode"`
	Address       string         `toml:"address"`                  // host:port nodes dial (public_addr)
	CAFingerprint string         `toml:"ca_fingerprint,omitempty"` // sha256:... from longarm-hub
	SSHHost       string         `toml:"ssh_host,omitempty"`       // SSH alias of the hub machine (when we operate it)
	Panel         string         `toml:"panel,omitempty"`          // panel listen address on the hub host, e.g. 127.0.0.1:7480
	ConfigDir     string         `toml:"config_dir,omitempty"`     // LONGARM_CONFIG_DIR for this hub; empty = Longarm default (~/.config/longarm)
	Version       string         `toml:"version,omitempty"`        // Longarm release used for workers we install
	Cloud         *Cloud         `toml:"cloud,omitempty"`
	// PanelAccess records how the web panel is reachable beyond the SSH
	// tunnel (`hub panel-access`); nil means loopback only.
	PanelAccess *PanelAccess `toml:"panel_access,omitempty"`
	CreatedAt   string       `toml:"created_at,omitempty"`
}

// Panel access modes (`lazylongarm hub panel-access`).
const (
	PanelLoopback = "loopback" // 127.0.0.1 on the hub host; reach it through an SSH tunnel
	PanelTailnet  = "tailnet"  // tailscale serve on the hub host: HTTPS on the tailnet only
	PanelPublic   = "public"   // longarm-hub serves HTTPS itself (Let's Encrypt) on the Internet
)

// PanelAccess is the panel exposure lazylongarm configured.
type PanelAccess struct {
	Mode      string `toml:"mode"`                 // PanelTailnet | PanelPublic
	URL       string `toml:"url,omitempty"`        // https://... the panel is served at
	Domain    string `toml:"domain,omitempty"`     // public: certificate name (public_url host)
	ACMEEmail string `toml:"acme_email,omitempty"` // public: Let's Encrypt contact
	Redirect  bool   `toml:"redirect,omitempty"`   // public: plain http :80 redirects to https
}

// PanelMode is the hub's panel access mode (loopback when unset).
func (h *Hub) PanelMode() string {
	if h == nil || h.PanelAccess == nil || h.PanelAccess.Mode == "" {
		return PanelLoopback
	}
	return h.PanelAccess.Mode
}

// PanelURL is the direct panel URL, "" in loopback mode.
func (h *Hub) PanelURL() string {
	if h.PanelMode() == PanelLoopback {
		return ""
	}
	return h.PanelAccess.URL
}

// Cloud records the firewall resources lazylongarm changed for a hub, so
// status can verify and uninstall can remove exactly those rules.
type Cloud struct {
	Provider      string   `toml:"provider"` // "azure"
	Subscription  string   `toml:"subscription,omitempty"`
	ResourceGroup string   `toml:"resource_group,omitempty"`
	VM            string   `toml:"vm,omitempty"`
	NSG           string   `toml:"nsg,omitempty"`
	Rules         []string `toml:"rules,omitempty"`
}

// Target is a machine lazylongarm manages as a Longarm worker. An empty
// SSHHost is this machine.
type Target struct {
	ID         string `toml:"id"`
	Name       string `toml:"name,omitempty"`
	SSHHost    string `toml:"ssh_host,omitempty"`
	Hub        string `toml:"hub,omitempty"`
	WorkerName string `toml:"worker_name,omitempty"`
	OS         string `toml:"os,omitempty"`
	Arch       string `toml:"arch,omitempty"`
	Install    string `toml:"install,omitempty"` // "push" (lazylongarm copied binaries to ~/.local/bin) | "existing"
	Service    string `toml:"service,omitempty"` // "system" | "none"
	AddedAt    string `toml:"added_at,omitempty"`
	// ClientName is the machine's Longarm client node (`peer add`): its
	// longarm can dispatch to other workers. "" = worker only.
	ClientName string `toml:"client_name,omitempty"`

	// Companion state, written by `lazylongarm companion dotfiles`.
	DotfilesBundle    string `toml:"dotfiles_bundle,omitempty"`     // bundle used (or to use) for this machine
	DotfilesRev       string `toml:"dotfiles_rev,omitempty"`        // source revision seen after the last bootstrap
	DotfilesAppliedAt string `toml:"dotfiles_applied_at,omitempty"` // RFC 3339

	// Companion state, written by `lazylongarm companion ferry setup`:
	// the ferry version and the backends signed in (names only, never
	// accounts or tokens).
	FerryVersion   string   `toml:"ferry_version,omitempty"`
	FerryBackends  []string `toml:"ferry_backends,omitempty"`
	FerryCheckedAt string   `toml:"ferry_checked_at,omitempty"` // RFC 3339
}

// Companions configures the tools lazylongarm sets up next to Longarm on
// fleet machines. Personal values (repository, bundles) live only here.
type Companions struct {
	Orca     []OrcaServer `toml:"orca,omitempty"`
	Dotfiles Dotfiles     `toml:"dotfiles,omitempty"`
	SSH      SSH          `toml:"ssh,omitempty"`
	Ferry    Ferry        `toml:"ferry,omitempty"`
}

// Ferry configures `lazylongarm companion ferry`: bulk transfers between
// fleet machines through a cloud relay instead of the hub's relay.
type Ferry struct {
	// Install is what `uv tool install` gets; empty = the ferry repository.
	Install string `toml:"install,omitempty"`
	// Backends set up by `companion ferry setup` when --backend is not given
	// (baidupcs, rclone, gh). Empty = baidupcs.
	Backends []string `toml:"backends,omitempty"`
	// Jobs are the pairs `companion ferry pair` wrote.
	Jobs []FerryJob `toml:"jobs,omitempty"`
}

// FerryJob records one job file written on two machines. It holds no
// credentials: logins stay in each machine's backend CLI.
type FerryJob struct {
	Name      string `toml:"name"`
	Sender    string `toml:"sender"`   // target id, or the SSH host for ad-hoc machines
	Receiver  string `toml:"receiver"` // likewise
	Source    string `toml:"source"`   // absolute path on the sender
	Dest      string `toml:"dest"`     // absolute path on the receiver
	Adapter   string `toml:"adapter"`
	Prefix    string `toml:"prefix"`
	CreatedAt string `toml:"created_at,omitempty"`
}

// UpsertJob inserts or replaces j by name.
func (f *Ferry) UpsertJob(j FerryJob) {
	for i := range f.Jobs {
		if f.Jobs[i].Name == j.Name {
			if j.CreatedAt == "" {
				j.CreatedAt = f.Jobs[i].CreatedAt
			}
			f.Jobs[i] = j
			return
		}
	}
	f.Jobs = append(f.Jobs, j)
	sort.SliceStable(f.Jobs, func(a, b int) bool { return f.Jobs[a].Name < f.Jobs[b].Name })
}

// SSH configures `lazylongarm companion ssh-config` (Longarm ssh aliases,
// Host longarm-<worker>) and `companion remotes --transport longarm`.
type SSH struct {
	// File is the alias file lazylongarm writes; empty =
	// ~/.ssh/lazylongarm/longarm.conf.
	File string `toml:"file,omitempty"`
	// Include is how the file reaches ssh: "auto" (a marked Include block
	// at the top of ~/.ssh/config unless chezmoi manages it), "yes" (always
	// that block) or "no" (never edit ~/.ssh/config). Empty = auto.
	Include string `toml:"include,omitempty"`
}

// Dotfiles configures `lazylongarm companion dotfiles`.
type Dotfiles struct {
	// Repo is the chezmoi source repository (URL, "user" or "user/repo").
	Repo string `toml:"repo,omitempty"`
	// Bootstrap is an optional shell command template run on the machine
	// instead of the built-in chezmoi install + init. Placeholders {repo},
	// {bundle}, {name}, {os}, {arch} and {distro} are replaced by
	// shell-quoted values.
	Bootstrap string `toml:"bootstrap,omitempty"`
	// DefaultBundle is used when neither the command line, the target nor
	// BundleByOS names one.
	DefaultBundle string `toml:"default_bundle,omitempty"`
	// BundleByOS maps a probed OS ("linux", "darwin") to a bundle.
	BundleByOS map[string]string `toml:"bundle_by_os,omitempty"`
	// Answers is how the built-in bootstrap answers chezmoi's prompts:
	// "ask" (in the terminal), "defaults", or a preset name. Empty = a
	// preset named like the machine's bundle, else ask.
	Answers string `toml:"answers,omitempty"`
	// Presets pre-answer chezmoi prompts: preset name → prompt text (the
	// question as the template's prompt*Once call words it, not the data
	// key) → value (string, integer or boolean).
	Presets map[string]map[string]any `toml:"presets,omitempty"`
}

// TUI preferences.
type TUI struct {
	RefreshSeconds int `toml:"refresh_seconds,omitempty"`
	// Mouse capture in the dashboard; unset = on. false keeps the terminal's
	// own text selection (the M key toggles it at runtime either way).
	Mouse *bool `toml:"mouse,omitempty"`
}

// MouseEnabled is the effective mouse preference (default on).
func (t TUI) MouseEnabled() bool { return t.Mouse == nil || *t.Mouse }

// Path returns the file this config was loaded from or will be saved to.
func (c *Config) Path() string { return c.path }

// Load reads path. A missing file yields an empty config unless explicit.
func Load(path string, explicit bool) (*Config, error) {
	c, err := read(path)
	if errors.Is(err, os.ErrNotExist) {
		if explicit {
			return nil, fmt.Errorf("config file %s does not exist", path)
		}
		return &Config{path: path}, nil
	}
	return c, err
}

// read parses and validates path, remembering the digest of what it read.
// Keys this build does not know are not an error: they are recorded (see
// UnknownKeys) and written back. Broken TOML, type mismatches and failed
// validation still are.
func read(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := toml.Unmarshal(data, c); err != nil {
		return nil, parseError(path, err)
	}
	raw := map[string]any{}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, parseError(path, err)
	}
	c.unknown = findUnknown(raw, reflect.TypeOf(*c), nil)
	c.path = path
	c.digest = digest(data)
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// parseError names the file and, when go-toml knows it, the line.
func parseError(path string, err error) error {
	var de *toml.DecodeError
	if errors.As(err, &de) {
		if row, _ := de.Position(); row > 0 {
			return fmt.Errorf("parse %s: line %d: %w", path, row, err)
		}
	}
	return fmt.Errorf("parse %s: %w", path, err)
}

// Validate checks identity and references.
func (c *Config) Validate() error {
	hubs := map[string]bool{}
	for _, h := range c.Hubs {
		if h.ID == "" || hubs[h.ID] {
			return fmt.Errorf("hub ids must be unique and non-empty (%q)", h.ID)
		}
		hubs[h.ID] = true
		switch h.Mode {
		case ModePublic, ModePrivate, ModeExisting:
		default:
			return fmt.Errorf("hub %s: unknown mode %q", h.ID, h.Mode)
		}
		if h.Address == "" {
			return fmt.Errorf("hub %s: address is required", h.ID)
		}
		if pa := h.PanelAccess; pa != nil {
			switch pa.Mode {
			case PanelLoopback, PanelTailnet:
			case PanelPublic:
				if pa.Domain == "" {
					return fmt.Errorf("hub %s: public panel access needs a domain", h.ID)
				}
			default:
				return fmt.Errorf("hub %s: unknown panel access mode %q", h.ID, pa.Mode)
			}
		}
	}
	names := map[string]bool{}
	for _, h := range c.Hubs {
		name := h.ProfileName()
		if h.Profile != nil && (h.ConfigDir == "" || h.Profile.PublicKey == "" || name == "" || Slug(name) != name) {
			return fmt.Errorf("hub %s: invalid client profile %q", h.ID, name)
		}
		if names[name] || (hubs[name] && h.ID != name) {
			return fmt.Errorf("client profile %q conflicts with another hub or profile", name)
		}
		names[name] = true
	}
	if c.DefaultHub != "" && !hubs[c.DefaultHub] {
		return fmt.Errorf("default_hub %q is not a configured hub", c.DefaultHub)
	}
	targets := map[string]bool{}
	for _, t := range c.Targets {
		if t.ID == "" || targets[t.ID] {
			return fmt.Errorf("target ids must be unique and non-empty (%q)", t.ID)
		}
		targets[t.ID] = true
		if t.Hub != "" && !hubs[t.Hub] {
			return fmt.Errorf("target %s references unknown hub %q", t.ID, t.Hub)
		}
	}
	if err := validateForwards(c.Forwards, hubs); err != nil {
		return err
	}
	if err := validateOrca(c.Companions.Orca, hubs); err != nil {
		return err
	}
	for _, s := range c.Companions.Orca {
		for _, f := range c.Forwards {
			if s.Port == f.LocalPort() {
				return fmt.Errorf("Orca port reserved by forward %s", f.Name)
			}
		}
	}
	return validateMounts(c.Mounts, hubs)
}

// DefaultID is independent of temporary selections, including for legacy entries.
func (c *Config) DefaultID() string {
	if c.DefaultHub == "" && len(c.Hubs) > 0 {
		return c.Hubs[0].ID
	}
	return c.DefaultHub
}

// Hub returns an explicit hub, the active selection, or the stored default.
func (c *Config) Hub(id string) (*Hub, bool) {
	if id == "" {
		id = c.ActiveHub
	}
	if id == "" {
		id = c.DefaultID()
	}
	for i := range c.Hubs {
		if c.Hubs[i].ID == id {
			return &c.Hubs[i], true
		}
	}
	return nil, false
}

// InScope treats a missing owner as the saved default, not the active override.
func (c *Config) InScope(owner string) bool {
	if len(c.Hubs) < 2 {
		return true
	}
	if owner == "" {
		owner = c.DefaultID()
	}
	h, ok := c.Hub("")
	return ok && h.ID == owner
}

func (c *Config) ScopedTargets() []Target {
	if len(c.Hubs) < 2 {
		return c.Targets
	}
	var out []Target
	for _, t := range c.Targets {
		if c.InScope(t.Hub) {
			out = append(out, t)
		}
	}
	return out
}

func (c *Config) ScopedForwards() []Forward {
	if len(c.Hubs) < 2 {
		return c.Forwards
	}
	var out []Forward
	for _, f := range c.Forwards {
		if c.InScope(f.Hub) {
			out = append(out, f)
		}
	}
	return out
}

// UpsertHub inserts or replaces h by ID; the first hub becomes the default.
func (c *Config) UpsertHub(h Hub) {
	for i := range c.Hubs {
		if c.Hubs[i].ID == h.ID {
			c.Hubs[i] = h
			return
		}
	}
	if h.CreatedAt == "" {
		h.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	c.Hubs = append(c.Hubs, h)
	if c.DefaultHub == "" {
		c.DefaultHub = c.Hubs[0].ID
	}
}

// RemoveHub deletes a hub, its targets and its saved Finder profiles.
func (c *Config) RemoveHub(id string) {
	hubs := c.Hubs[:0]
	for _, h := range c.Hubs {
		if h.ID != id {
			hubs = append(hubs, h)
		}
	}
	c.Hubs = hubs
	targets := c.Targets[:0]
	for _, t := range c.Targets {
		if t.Hub != id {
			targets = append(targets, t)
		}
	}
	c.Targets = targets
	mounts := c.Mounts[:0]
	for _, m := range c.Mounts {
		if m.Hub != id {
			mounts = append(mounts, m)
		}
	}
	c.Mounts = mounts
	if c.DefaultHub == id {
		c.DefaultHub = ""
		if len(c.Hubs) > 0 {
			c.DefaultHub = c.Hubs[0].ID
		}
	}
}

// CheckTargetOwner runs before enrollment and again on the locked config.
func (c *Config) CheckTargetOwner(id, hub string) error {
	for _, old := range c.Targets {
		if old.ID != id {
			continue
		}
		owner := old.Hub
		if owner == "" {
			owner = c.DefaultID()
		}
		if owner != "" && owner != hub {
			return fmt.Errorf("target id %q belongs to hub %q, not %q; use a different target id", id, owner, hub)
		}
	}
	return nil
}

// UpsertTarget inserts or replaces t by ID. Replacing keeps the original
// added_at, client name and the companion state when t leaves them empty, so
// rerunning `worker add` does not forget what `peer add`, `companion
// dotfiles` or `companion ferry setup` recorded.
func (c *Config) UpsertTarget(t Target) error {
	if t.Hub == "" {
		if h, ok := c.Hub(""); ok {
			t.Hub = h.ID
		}
	}
	if err := c.CheckTargetOwner(t.ID, t.Hub); err != nil {
		return err
	}
	for i := range c.Targets {
		if c.Targets[i].ID == t.ID {
			old := c.Targets[i]
			if t.AddedAt == "" {
				t.AddedAt = old.AddedAt
			}
			if t.ClientName == "" {
				t.ClientName = old.ClientName
			}
			if t.DotfilesBundle == "" && t.DotfilesRev == "" && t.DotfilesAppliedAt == "" {
				t.DotfilesBundle, t.DotfilesRev, t.DotfilesAppliedAt = old.DotfilesBundle, old.DotfilesRev, old.DotfilesAppliedAt
			}
			if t.FerryVersion == "" && len(t.FerryBackends) == 0 && t.FerryCheckedAt == "" {
				t.FerryVersion, t.FerryBackends, t.FerryCheckedAt = old.FerryVersion, old.FerryBackends, old.FerryCheckedAt
			}
			c.Targets[i] = t
			return nil
		}
	}
	if t.AddedAt == "" {
		t.AddedAt = time.Now().UTC().Format(time.RFC3339)
	}
	c.Targets = append(c.Targets, t)
	sort.SliceStable(c.Targets, func(i, j int) bool { return c.Targets[i].ID < c.Targets[j].ID })
	return nil
}

// TargetByName finds a target by id or name.
func (c *Config) TargetByName(name string) (*Target, bool) {
	for i := range c.Targets {
		if c.InScope(c.Targets[i].Hub) && (c.Targets[i].ID == name || c.Targets[i].Name == name) {
			return &c.Targets[i], true
		}
	}
	return nil, false
}

// TargetByHost finds the target managed through sshHost ("" = local).
func (c *Config) TargetByHost(sshHost string) (*Target, bool) {
	for i := range c.Targets {
		if c.InScope(c.Targets[i].Hub) && c.Targets[i].SSHHost == sshHost {
			return &c.Targets[i], true
		}
	}
	return nil, false
}

// Update is how commands change the config: a short read-modify-write
// under the lock. It re-reads the file, applies mutate to that fresh copy,
// validates and writes it, and then makes c reflect what was written. Edits
// that other processes saved since c was loaded survive (two `worker add`
// runs that finish minutes apart both keep their target), and a retry after
// a failure starts again from the current file. mutate should change only
// the entries its operation owns; for those, the last writer wins. When
// mutate returns an error nothing is written and c is left as it was.
func (c *Config) Update(mutate func(*Config) error) error {
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	fresh, err := read(c.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		fresh = &Config{path: c.path}
	case err != nil:
		return err
	}
	fresh.ActiveHub = c.ActiveHub
	if err := mutate(fresh); err != nil {
		return err
	}
	if err := fresh.write(); err != nil {
		return err
	}
	*c = *fresh
	return nil
}

// Save writes the whole in-memory document, refusing to overwrite edits made
// by another process since Load (ErrConflict). Commands that change some
// entries use Update instead, which merges with concurrent edits.
func (c *Config) Save() error {
	if err := c.Validate(); err != nil {
		return err
	}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	current, err := os.ReadFile(c.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if c.digest != "" {
			return ErrConflict
		}
	case err != nil:
		return err
	default:
		if digest(current) != c.digest {
			return ErrConflict
		}
	}
	return c.write()
}

// lock takes the config's lock file, creating the directory if needed.
func (c *Config) lock() (func(), error) {
	if c.path == "" {
		return nil, errors.New("config path is unknown")
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return nil, err
	}
	return lockFile(c.path + ".lock")
}

// write validates c and replaces the file atomically, keeping the keys this
// build does not know (see unknown.go); the caller holds the lock. c's digest
// then matches the file.
func (c *Config) write() error {
	if err := c.Validate(); err != nil {
		return err
	}
	dir := filepath.Dir(c.path)
	var body bytes.Buffer
	enc := toml.NewEncoder(&body)
	enc.SetIndentTables(true)
	if err := enc.Encode(c); err != nil {
		return err
	}
	merged, kept, err := c.withUnknown(body.Bytes())
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString("# lazylongarm configuration (written by lazylongarm; safe to edit while it is not running)\n")
	buf.Write(merged)
	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), c.path); err != nil {
		return err
	}
	c.digest = digest(buf.Bytes())
	c.unknown = kept
	return nil
}

// Slug turns a display name into an identifier.
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
