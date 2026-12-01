package cli

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/config"
	"github.com/spf13/cobra"
)

const newConfigTemplate = `# lazylongarm configuration
# Reference: https://github.com/daviddwlee84/lazylongarm/blob/main/docs/operating-guide.md
`

func settingsEditCommand(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "edit",
		Short: "Open the config file in $VISUAL / $EDITOR; it is checked before it is saved",
		Long: `Open the config file in $VISUAL, else $EDITOR, else vi. The editor works
on a copy; when it exits, the copy is parsed and validated (the same checks
lazylongarm runs on load) and only then replaces the config, comments and
layout kept. A copy that does not pass can be edited again; nothing is
written until it passes. If another lazylongarm run saved the config while
you edited, your copy is kept and its path printed instead. It needs a
terminal.`,
		Example: `  lazylongarm settings edit
  EDITOR="code --wait" lazylongarm settings edit`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			path, _, err := config.ResolvePath(o.configPath)
			if err != nil {
				return err
			}
			if !o.deps.Terminal(cmd.InOrStdin(), cmd.OutOrStdout()) {
				// An editor without a terminal waits forever.
				return usage("settings edit opens an editor and needs a terminal (the file: lazylongarm settings path)")
			}
			return editConfig(cmd, path)
		},
	}
}

// editorCommand is the user's editor: $VISUAL, $EDITOR, then vi. The value
// may carry arguments ("code --wait"), so it runs through sh.
func editorCommand(file string) *exec.Cmd {
	ed := strings.TrimSpace(os.Getenv("VISUAL"))
	if ed == "" {
		ed = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if ed == "" {
		ed = "vi"
	}
	return exec.Command("sh", "-c", ed+` "$1"`, "lazylongarm-editor", file)
}

func editConfig(cmd *cobra.Command, path string) error {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	orig, err := os.ReadFile(path)
	draft := orig
	switch {
	case errors.Is(err, os.ErrNotExist):
		orig, draft = nil, []byte(newConfigTemplate)
	case err != nil:
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-edit-*.toml")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(draft); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	lines := bufio.NewReader(cmd.InOrStdin())
	for {
		ed := editorCommand(tmpPath)
		ed.Stdout, ed.Stderr = out, errOut
		if f, ok := cmd.InOrStdin().(*os.File); ok { // editors need the terminal, not a pipe
			ed.Stdin = f
		}
		if err := ed.Run(); err != nil {
			return fmt.Errorf("editor: %w (set $VISUAL or $EDITOR)", err)
		}
		data, err := os.ReadFile(tmpPath)
		if err != nil {
			return err
		}
		if bytes.Equal(data, draft) || (orig != nil && bytes.Equal(data, orig)) {
			fmt.Fprintln(errOut, "No changes.")
			return nil
		}
		unknown, cerr := config.Check(data)
		if cerr == nil {
			werr := config.WriteRaw(path, orig, data)
			if errors.Is(werr, config.ErrChangedOnDisk) {
				keep = true
				return fmt.Errorf("%w; your edit is kept in %s (merge it by hand)", werr, tmpPath)
			}
			if werr != nil {
				return werr
			}
			fmt.Fprintf(errOut, "Saved %s\n", path)
			if len(unknown) > 0 {
				fmt.Fprintf(errOut, "! keys this version does not know (kept as written): %s\n", strings.Join(unknown, ", "))
			}
			return nil
		}
		fmt.Fprintf(errOut, "✗ %v\n", cerr)
		fmt.Fprint(errOut, "Edit again? [Y/n] ")
		answer, _ := lines.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a == "n" || a == "no" {
			return errors.New("not saved: the config is unchanged")
		}
	}
}
