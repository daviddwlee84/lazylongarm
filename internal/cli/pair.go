package cli

import (
	"encoding/hex"
	"fmt"
	"regexp"

	"github.com/daviddwlee84/lazylongarm/internal/flows"
	"github.com/daviddwlee84/lazylongarm/internal/hubshare"
	"github.com/daviddwlee84/lazylongarm/internal/wizard"
	"github.com/spf13/cobra"
)

// Only interpolate inert shell arguments in the cross-platform command.
var pairAddress = regexp.MustCompile(`^[a-zA-Z0-9\[][a-zA-Z0-9.:_\[\]-]*$`)

func userPairCommand(o *options) *cobra.Command {
	var hub, role string
	var idp bool
	cmd := &cobra.Command{
		Use:   "pair USER [--role client|worker|both]",
		Short: "Check an account and print pairing instructions for a new computer",
		Long:  "Read-only. The new machine requests the code. Approval binds it to the browser's signed-in account. This command cannot bind a code to the requested user or approve it.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !flows.ValidUserName(name) {
				return usage("invalid user name")
			}
			h, c, err := o.hubClient(hub)
			if err != nil {
				return err
			}
			users, err := c.AdminUsers(cmd.Context())
			if err != nil {
				return err
			}
			u, ok := users.Find(name)
			if !ok || u.Disabled {
				return usage("choose an active user on this hub")
			}
			if !u.Panel && !idp {
				if u.DeviceCount == 0 && u.WorkerCount == 0 {
					return usage("%s has no user panel login. Before joining or sharing, create it on the correct hub with longarm admin user set %s --panel and save the password and TOTP privately. For provider sign-in use --idp", name, name)
				}
				return usage("%s already has machines and no user panel login. Do not approve as another user. On a supported hub and client (e.g. v0.1.46), run longarm panel-login on a device signed in as %s. v0.1.42 lacks this feature. For provider sign-in use --idp", name, name)
			}
			fp := hubshare.NormalizeFingerprint(h.CAFingerprint)
			b, err := hex.DecodeString(fp)
			if err != nil || len(b) != 32 || !pairAddress.MatchString(h.Address) || !pairAddress.MatchString(h.ID) {
				return usage("verify the hub ID, address and full SHA-256 fingerprint before pairing")
			}
			if role == "" && o.interactive(cmd) {
				role, err = wizard.Choose(cmd.Context(), "Pair a device for "+name, []wizard.Choice{{Value: "client", Label: "Client · use workers"}, {Value: "both", Label: "Client and worker · also run jobs here"}, {Value: "worker", Label: "Worker · run jobs here"}}, cmd.InOrStdin(), cmd.OutOrStdout())
				if err != nil {
					return err
				}
			}
			if role == "" {
				role = "client"
			}
			var login string
			switch role {
			case "client":
				login = "longarm login " + h.Address + " --link"
			case "worker", "both":
				login = "longarmd login " + h.Address + " --role " + role
			default:
				return usage("--role must be client, worker or both")
			}
			login += " --no-browser --ca-fingerprint " + fp
			panel := "lazylongarm --hub " + h.ID + " hub panel --no-browser"
			warning := fmt.Sprintf("Approve only if /link shows Signed in as %s, the correct machine and requested roles. Deny any administrator certificate.", name)
			if o.json {
				return writeJSON(cmd.OutOrStdout(), map[string]string{"hub": h.ID, "user": name, "role": role, "command": login, "panel_command": panel, "warning": warning})
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Pair %s · %s · %s\n%s\n\n", name, h.ID, role, warning)
			fmt.Fprintf(out, "1. Open the hub panel in a private browser window and sign in as %s. If needed, get the local URL with\n   %s\n", name, panel)
			fmt.Fprintf(out, "2. On the new computer run\n   %s\n", login)
			fmt.Fprintln(out, "3. Open /link on the same panel. Enter the code from the new computer and check the identity before approval.")
			if role != "worker" {
				fmt.Fprintf(out, "4. Verify longarm whoami reports user %s and role client. Check longarm worker ls.\n", name)
			}
			if role != "client" {
				fmt.Fprintln(out, "On Windows start the worker in your own session with longarmd session-mode install. Verify with longarmd doctor.")
			}
			return nil
		}}
	cmd.Flags().StringVar(&hub, "hub", "", "client hub")
	cmd.Flags().StringVar(&role, "role", "", "client, worker or both (prompt in a terminal, otherwise client)")
	cmd.Flags().BoolVar(&idp, "idp", false, "use an existing identity provider sign-in instead of a local panel login")
	return cmd
}
