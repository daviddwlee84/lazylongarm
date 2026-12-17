package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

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
	choices := []wizard.Choice{{Value: "new", Label: "Mount another directory"}}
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
	for len(sessions) > 0 {
		choice, err := wizard.Choose(ctx, "Finder mounts", choices, in, out)
		if err != nil {
			return err
		}
		if choice == "new" {
			break
		}
		action, id, _ := strings.Cut(choice, ":")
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
		{Key: "remote", Label: "Remote path", Value: f.remote, Required: true, Help: "Absolute directory on the worker, e.g. /data/results"},
		{Key: "backend", Label: "Backend", Value: f.backend, Kind: wizard.Select, Options: []wizard.Choice{{Value: "nfs", Label: "NFS · native, read-only, no local login"}, {Value: "webdav", Label: "WebDAV · Finder ⌘K, login required"}}},
		{Key: "rw", Label: "Allow writes", Kind: wizard.Toggle, Value: strconv.FormatBool(f.rw), Help: "WebDAV only. Allows editing and deleting remote files."},
		{Key: "finder", Label: "Open in Finder", Kind: wizard.Toggle, Value: strconv.FormatBool(!f.noOpen)},
		{Key: "save", Label: "Save as", Value: f.save, Help: "Optional new profile name; write access is not saved."},
	}
	text := fmt.Sprintf("Hub %s · worker %s", hub, f.worker)
	for {
		values, err := wizard.EditDraft(ctx, wizard.Spec{Title: "Mount in Finder", Description: text, SubmitLabel: "Review", Fields: fields}, in, out)
		if err != nil {
			return err
		}
		for i := range fields {
			fields[i].Value = values[fields[i].Key]
		}
		f.remote, f.backend, f.save = values["remote"], values["backend"], values["save"]
		f.rw, f.noOpen = values["rw"] == "true", values["finder"] != "true"
		err = m.start(cmd, f, "")
		var invalid *UsageError
		switch {
		case errors.Is(err, errBack):
			continue
		case errors.As(err, &invalid):
			text = fmt.Sprintf("Hub %s · worker %s · %s", hub, f.worker, invalid.Message)
		default:
			return err
		}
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
		if s.Spec.Backend == "webdav" {
			fmt.Fprintf(out, "Finder → Connect to Server (⌘K): %s\nShow login: lazylongarm mount login %s\n", s.Location, s.ID)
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
		return m.showLogin(cmd, s)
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
	ok, err := wizard.Confirm(cmd.Context(), "Reveal temporary WebDAV login?", fmt.Sprintf("Only show this login on a private terminal.\nSession %s · %s/%s\n%s", s.ID, s.Spec.Hub, s.Spec.Worker, s.Location), in, out)
	if err != nil || !ok {
		return err
	}
	user, pass, err := m.login(cmd.Context(), s.ID)
	if err != nil {
		return err
	}
	_, err = wizard.Edit(cmd.Context(), wizard.Spec{Title: "Finder · Registered User: " + user, Description: "Use this session login only for " + s.Location + ". Do not save it to Keychain.", SubmitLabel: "Hide", Fields: []wizard.Field{
		{Key: "login", Kind: wizard.Select, Options: []wizard.Choice{{Value: "hide", Label: "Password: " + pass}}},
	}}, in, out)
	if errors.Is(err, wizard.ErrCanceled) {
		return nil
	}
	return err
}
