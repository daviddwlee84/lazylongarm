package cli

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/daviddwlee84/lazylongarm/internal/mount"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

func (m mountCLI) form(cmd *cobra.Command, hub string, f mountFlags) error {
	ctx := cmd.Context()
	in, out := cmd.InOrStdin(), cmd.OutOrStdout()
	rows, err := m.list()
	if err != nil {
		return err
	}
	choices := mountChoices(m.cfg.Mounts, hub, f.worker)
	sessions := map[string]mount.Session{}
	for _, s := range rows {
		if s.Spec.Worker != f.worker || s.Spec.Hub != hub {
			continue
		}
		sessions[s.ID] = s
		desc := publicMount(s).String()
		if s.State == "mounted" || s.State == "waiting" {
			choices = append(choices, wizard.Choice{Value: "open:" + s.ID, Label: "Reopen " + desc})
		}
		choices = append(choices, wizard.Choice{Value: "close:" + s.ID, Label: "Close " + desc})
	}
	for len(choices) > 1 {
		choice, err := wizard.Choose(ctx, "Finder mounts", choices, in, out)
		if err != nil {
			return err
		}
		if choice == "new" {
			break
		}
		action, id, _ := strings.Cut(choice, ":")
		if action == "profile" {
			p, ok := m.cfg.MountByName(id)
			if !ok || p.Hub != hub || p.Worker != f.worker {
				return wizard.ErrCanceled
			}
			saved := mountFlags{worker: p.Worker, remote: p.Path, backend: p.Backend, profile: p.Name, noOpen: f.noOpen}
			if err := m.start(cmd, saved, p.Identity); !errors.Is(err, errBack) {
				return err
			}
			continue
		}
		s, ok := sessions[id]
		if !ok {
			return wizard.ErrCanceled
		}
		if action == "open" {
			spec, err := m.prepare(m.cfg, s.Spec.Worker, s.Spec.Path, s.Spec.Backend, s.Spec.RW)
			if err != nil {
				return err
			}
			if spec != s.Spec {
				return fmt.Errorf("client changed; inspect mount ls before reopening")
			}
			return m.present(cmd, s, true)
		}
		if err := m.stop(cmd, s, applyOptions{}); !errors.Is(err, errBack) {
			return err
		}
	}
	fields := []wizard.Field{
		{Key: "remote", Label: "Remote path", Value: f.remote, Required: true, Help: "Absolute directory, e.g. /data · Ctrl+B to browse from here"},
		{Key: "backend", Label: "Backend", Value: f.backend, Kind: wizard.Select, Options: []wizard.Choice{{Value: "nfs", Label: "NFS · native, read-only, no local login"}, {Value: "webdav", Label: "WebDAV · Finder ⌘K, login required"}}},
		{Key: "rw", Label: "Allow writes", Kind: wizard.Toggle, Value: strconv.FormatBool(f.rw), Help: "WebDAV only. Allows editing and deleting remote files."},
		{Key: "finder", Label: "Open in Finder", Kind: wizard.Toggle, Value: strconv.FormatBool(!f.noOpen)},
		{Key: "save", Label: "Save as", Value: f.save, Help: "Optional: lowercase letters, digits, - or _ · write access is not saved."},
	}
	spec := wizard.Spec{Title: "Mount in Finder", Description: fmt.Sprintf("Hub %s · worker %s", hub, f.worker), SubmitLabel: "Review", Fields: fields, BrowseField: "remote"}
	spec.Validate = func(values map[string]string) (string, string) { return m.validate(f.withDraft(values)) }
	for {
		values, err := wizard.EditDraft(ctx, spec, in, out)
		if err != nil && !errors.Is(err, wizard.ErrBrowse) {
			return err
		}
		spec.FieldError = ""
		for i := range fields {
			fields[i].Value = values[fields[i].Key]
		}
		f = f.withDraft(values)
		if errors.Is(err, wizard.ErrBrowse) {
			selected, err := m.browse(cmd, f)
			if err == nil {
				fields[0].Value = selected
			} else if !errors.Is(err, wizard.ErrCanceled) {
				spec.FieldError = err.Error()
			}
			continue
		}
		if err := m.start(cmd, f, ""); !errors.Is(err, errBack) {
			return err
		}
	}
}

func (f mountFlags) withDraft(values map[string]string) mountFlags {
	f.remote, f.backend, f.save = values["remote"], values["backend"], values["save"]
	f.rw, f.noOpen = values["rw"] == "true", values["finder"] != "true"
	return f
}

func (m mountCLI) validate(f mountFlags) (string, string) {
	if !config.ValidMountPath(f.remote) {
		return "remote", "Use an absolute path without dot segments, backslashes or trailing separators"
	}
	if f.backend != "nfs" && f.backend != "webdav" {
		return "backend", "--backend must be nfs or webdav"
	}
	if f.rw && f.backend != "webdav" {
		return "rw", "NFS is read-only. Turn off Allow writes or select WebDAV (--backend webdav)."
	}
	if f.save != "" {
		if err := m.cfg.CheckMountName(f.save); err != nil {
			return "save", err.Error()
		}
	}
	return "", ""
}

func (m mountCLI) browse(cmd *cobra.Command, f mountFlags) (string, error) {
	if !config.ValidMountPath(f.remote) {
		return "", errors.New("Enter an absolute starting directory, e.g. /data")
	}
	s, err := m.prepare(m.cfg, f.worker, f.remote, "webdav", false)
	if err != nil {
		return "", err
	}
	ctx := cmd.Context()
	stop := m.waiting(cmd, "Checking the worker identity")
	browser, err := mount.NewBrowser(ctx, s)
	stop()
	if err != nil {
		return "", err
	}
	defer browser.Close()
	dir := f.remote
	for {
		stop := m.waiting(cmd, "Listing remote directories")
		names, err := browser.Directories(ctx, dir)
		stop()
		if err != nil {
			return "", err
		}
		choices := []wizard.Choice{{Value: ".", Label: "Select this directory"}}
		if dir != f.remote {
			choices = append(choices, wizard.Choice{Value: "..", Label: "↑ Parent directory"})
		}
		for _, name := range names {
			choices = append(choices, wizard.Choice{Value: name, Label: name + "/"})
		}
		selected, err := wizard.Choose(ctx, "Browse · "+dir, choices, cmd.InOrStdin(), cmd.OutOrStdout())
		if err != nil {
			return "", err
		}
		if selected == "." {
			return dir, nil
		}
		dir = path.Join(dir, selected)
	}
}

func (m mountCLI) present(cmd *cobra.Command, s mount.Session, openFinder bool) error {
	out := cmd.OutOrStdout()
	row := publicMount(s)
	if m.json {
		if err := writeJSON(out, row); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(out, row)
		if s.Spec.Backend == "webdav" && s.State == "waiting" {
			fmt.Fprintf(out, "Finder → Connect to Server (⌘K): %s\nRegistered User: finder · use the temporary password, NOT your Mac or SSH password.\nShow login: lazylongarm mount login %s\n", s.Location, s.ID)
		}
	}
	if m.dashboardStatus != nil {
		*m.dashboardStatus = fmt.Sprintf("Finder %s: %s (%s)", s.ID, s.State, s.Location)
	}
	if !openFinder {
		return nil
	}
	if err := m.reveal(cmd.Context(), s.ID); err != nil {
		return fmt.Errorf("session %s is %s but Finder could not open it: %w; inspect mount ls or mount close %s", s.ID, s.State, err, s.ID)
	}
	if s.Spec.Backend == "webdav" && s.State == "waiting" && m.interactive(cmd) {
		if err := m.showLogin(cmd, s); err != nil {
			return err
		}
		updated, err := m.lookup(s.ID)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("WebDAV %s: %s", s.ID, updated.State)
		if updated.State == "waiting" {
			text += " · Finder ⌘K → " + updated.Location + " · lazylongarm mount login " + s.ID
		}
		if m.dashboardStatus != nil {
			*m.dashboardStatus = text
		}
		fmt.Fprintln(out, text)
	}
	return nil
}

func (m mountCLI) showLogin(cmd *cobra.Command, s mount.Session) error {
	in, out := cmd.InOrStdin(), cmd.OutOrStdout()
	// Never print the secret as normal command output. Wizard screens use the
	// alternate buffer and restore the terminal on exit, including on Ctrl+C.
	if m.json || !terminals(in, out) {
		return usage("mount login requires an interactive terminal without --json")
	}
	ok, err := wizard.Confirm(cmd.Context(), "Reveal temporary WebDAV login?", fmt.Sprintf("Finder ⌘K → Registered User: finder. Not your SSH or Mac password.\nOnly reveal on a private terminal. Do not save in Keychain.\nSession %s · %s/%s\n%s", s.ID, s.Spec.Hub, s.Spec.Worker, s.Location), in, out)
	if err != nil || !ok {
		return err
	}
	user, pass, err := m.login(cmd.Context(), s.ID)
	if err != nil {
		return err
	}
	_, err = wizard.Edit(cmd.Context(), wizard.Spec{Title: "Finder · Registered User: " + user, Description: "Finder ⌘K → " + s.Location + ". Do not save it to Keychain.", SubmitLabel: "Hide", Fields: []wizard.Field{
		{Key: "login", Kind: wizard.Select, Options: []wizard.Choice{{Value: "hide", Label: "Password: " + pass}}},
	}}, in, out)
	if errors.Is(err, wizard.ErrCanceled) {
		return nil
	}
	return err
}

func mountChoices(profiles []config.Mount, hub, worker string) []wizard.Choice {
	choices := []wizard.Choice{{Value: "new", Label: "Mount another directory"}}
	for _, p := range profiles {
		if p.Hub == hub && p.Worker == worker {
			choices = append(choices, wizard.Choice{Value: "profile:" + p.Name, Label: fmt.Sprintf("Saved: %s · %s · %s (read-only)", p.Name, p.Path, p.Backend)})
		}
	}
	return choices
}
