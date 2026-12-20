package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/daviddwlee84/lazylongarm/internal/flows"
	"github.com/daviddwlee84/lazylongarm/internal/longarm"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

const sharingNotice = "Allow sharing own workers with users, teams or everyone. No automatic grants."

type inviteDraft struct {
	name, path   string
	ttl          time.Duration
	jobs         int
	panel, share bool
}

func editInvite(cmd *cobra.Command, ttl time.Duration, jobs int, panel, share bool, path string) (inviteDraft, error) {
	var d inviteDraft
	v, err := wizard.Edit(cmd.Context(), wizard.Spec{Title: "Invite user", Description: "Create a regular account. New owned workers start private.", SubmitLabel: "Review", Fields: []wizard.Field{
		{Key: "name", Label: "User name", Required: true, Help: "Start with a lowercase letter. Up to 17 letters, digits, - or _."},
		{Key: "ttl", Label: "Code lifetime", Value: ttl.String(), Required: true, Help: "For example 24h or 30m"},
		{Key: "jobs", Label: "Max active jobs", Value: strconv.Itoa(jobs), Required: true, Help: "0 for unlimited"},
		{Key: "panel", Label: "Panel login", Value: strconv.FormatBool(panel), Kind: wizard.Toggle, Help: "Enable now if needed for later device sign-in."},
		{Key: "share", Label: "Can share", Value: strconv.FormatBool(share), Kind: wizard.Toggle, Help: sharingNotice},
		{Key: "path", Label: "Invite file", Value: path, Help: "Blank saves <user>-invite.md in your home directory. Never overwrites."},
	}}, cmd.InOrStdin(), cmd.OutOrStdout())
	if err != nil {
		return d, err
	}
	d.name, d.path = strings.TrimSpace(v["name"]), strings.TrimSpace(v["path"])
	if !flows.ValidUserName(d.name) {
		return d, usage("invalid user name")
	}
	if d.path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return d, err
		}
		d.path = filepath.Join(home, d.name+"-invite.md")
	}
	d.ttl, err = time.ParseDuration(v["ttl"])
	if err != nil {
		return d, usage("invalid code lifetime")
	}
	d.jobs, err = strconv.Atoi(v["jobs"])
	if err != nil {
		return d, usage("invalid job limit")
	}
	d.panel, d.share = v["panel"] == "true", v["share"] == "true"
	return d, nil
}

func (o *options) reviewAccess(cmd *cobra.Command, yes bool, title, body string) error {
	if yes {
		return nil
	}
	if !o.interactive(cmd) {
		return usage("review the change in a terminal or pass --yes")
	}
	ok, err := wizard.Confirm(cmd.Context(), title, body, cmd.InOrStdin(), cmd.OutOrStdout())
	if err != nil {
		return err
	}
	if !ok {
		return wizard.ErrCanceled
	}
	return nil
}

func setSharing(cmd *cobra.Command, c *longarm.Client, name string, enabled bool) error {
	_, err := c.Run(cmd.Context(), 30*time.Second, nil, "admin", "user", "set", name, "--can-share="+strconv.FormatBool(enabled))
	return err
}

func userSetCommand(o *options) *cobra.Command {
	var hub string
	var enabled, yes bool
	cmd := &cobra.Command{Use: "set USER --can-share=true|false", Args: cobra.ExactArgs(1), Short: "Change a user's permission to share workers", RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if !flows.ValidUserName(name) || !cmd.Flags().Changed("can-share") {
			return usage("provide a user and --can-share=true or --can-share=false")
		}
		h, c, err := o.hubClient(hub)
		if err != nil {
			return err
		}
		users, err := c.AdminUsers(cmd.Context())
		if err != nil {
			return err
		}
		if _, ok := users.Find(name); !ok {
			return usage("unknown user %q", name)
		}
		body := "Existing grants remain. Remove them before disabling sharing. Admin certificates can still share their own workers."
		if enabled {
			body = sharingNotice
		}
		if err := o.reviewAccess(cmd, yes, fmt.Sprintf("%s · %s · can share = %t", h.ID, name, enabled), body); err != nil {
			return err
		}
		if err := setSharing(cmd, c, name, enabled); err != nil {
			return err
		}
		if o.json {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"user": name, "can_share": enabled})
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s · can share = %t\n", name, enabled)
		return nil
	}}
	cmd.Flags().StringVar(&hub, "hub", "", "client hub")
	cmd.Flags().BoolVar(&enabled, "can-share", false, sharingNotice)
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation")
	return cmd
}

func workerShareCommand(o *options, verb string) *cobra.Command {
	var hub, user string
	var yes, recipientReady bool
	cmd := &cobra.Command{
		Use:               verb + " WORKER --user USER",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: o.completeMachines(true),
		Short:             map[string]string{"share": "Grant one user access to your worker", "unshare": "Remove one user's direct grant on your worker"}[verb],
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			h, c, err := o.hubClient(hub)
			if err != nil {
				return err
			}
			who, err := c.WhoAmI(cmd.Context())
			if err != nil {
				return err
			}
			list, err := c.Workers(cmd.Context())
			if err != nil {
				return err
			}
			var node *longarm.Node
			for i, n := range list.Nodes {
				if n.Name == name && n.IsWorker() && n.State == "approved" {
					node = &list.Nodes[i]
					break
				}
			}
			if node == nil || who.User == "" || node.Owner != who.User || strings.HasPrefix(name, "-") {
				return usage("choose an approved worker owned by your current user")
			}
			if who.Role != "admin" && !who.CanShare {
				return usage("ask an admin to enable sharing for %s", who.User)
			}
			if user == "" && o.interactive(cmd) && !yes {
				field := wizard.Field{Key: "user", Label: "User name", Required: true}
				if verb == "share" && who.Role == "admin" {
					users, err := c.AdminUsers(cmd.Context())
					if err != nil {
						return err
					}
					field.Kind = wizard.Select
					for _, u := range users.Users {
						if !u.Disabled && u.Name != who.User && u.DeviceCount > 0 {
							field.Options = append(field.Options, wizard.Choice{Value: u.Name, Label: u.Name})
						}
					}
					if len(field.Options) == 0 {
						return usage("no eligible recipients: wait for the other user to join their first device before sharing")
					}
				}
				if verb == "unshare" {
					if node.Shares == nil || len(node.Shares.Users) == 0 {
						return usage("no direct user grants on %s", name)
					}
					field.Kind = wizard.Select
					for _, recipient := range node.Shares.Users {
						field.Options = append(field.Options, wizard.Choice{Value: recipient, Label: recipient})
					}
				}
				values, err := wizard.Edit(cmd.Context(), wizard.Spec{
					Title: verb + " · " + name, Description: "Current grants: " + dash(node.Shares.String()),
					SubmitLabel: "Review", Fields: []wizard.Field{field},
				}, cmd.InOrStdin(), cmd.OutOrStdout())
				if err != nil {
					return err
				}
				user = strings.TrimSpace(values["user"])
			}
			if !flows.ValidUserName(user) || user == who.User {
				return usage("provide another user with --user")
			}
			body := fmt.Sprintf("Hub %s · owner %s · worker %s · recipient %s\n", h.ID, who.User, name, user)
			if verb == "share" {
				if who.Role != "admin" {
					body += "Confirm the recipient already has a signed-in client. An early share blocks their first join code.\n"
					if yes && !recipientReady {
						return usage("a client cannot check device counts. Confirm the recipient has joined their first device and pass --recipient-ready with --yes")
					}
				}
				body += "This allows running commands on this worker only. No reverse grant.\n"
				if node.Isolation != "per-user" {
					body += "Warning: shared OS account. Its files, SSH keys and client credentials may give access to other machines. Check these first."
				}
			} else {
				body += "Other grants through teams or everyone may still apply."
			}
			if err := o.reviewAccess(cmd, yes, verb+" "+name, body); err != nil {
				return err
			}
			// Read again after review. The last device may have left while the picker was open.
			if verb == "share" && who.Role == "admin" {
				users, err := c.AdminUsers(cmd.Context())
				if err != nil {
					return fmt.Errorf("check recipient before sharing: %w", err)
				}
				u, ok := users.Find(user)
				if !ok || u.Disabled {
					return usage("choose an active user on this hub")
				}
				if u.DeviceCount == 0 {
					return usage("%s has no signed-in client. Sharing now can block their first join code. Have them sign in first, verify with lazylongarm user ls, then retry", user)
				}
			}
			if _, err := c.Run(cmd.Context(), 30*time.Second, nil, "worker", verb, name, "--user", user); err != nil {
				return err
			}
			if o.json {
				return writeJSON(cmd.OutOrStdout(), map[string]string{"action": verb, "worker": name, "user": user})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s · %s · %s complete\n", name, user, verb)
			return nil
		}}
	cmd.Flags().StringVar(&hub, "hub", "", "client hub")
	cmd.Flags().StringVar(&user, "user", "", "recipient of the direct grant")
	if verb == "share" {
		cmd.Flags().BoolVar(&recipientReady, "recipient-ready", false, "non-admin scripts only: confirm the recipient has a signed-in client (required with --yes)")
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation")
	return cmd
}
