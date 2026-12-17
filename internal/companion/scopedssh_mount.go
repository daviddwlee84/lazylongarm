package companion

import (
	"context"
	"fmt"
	"strings"
)

// MountRoute also requires the exact directory and host key policy for a
// single-hub alias. A persistent mount must not accept a legacy loose match.
func (t Tools) MountRoute(ctx context.Context, alias, worker, dir, binary string) error {
	out, err := t.Run(ctx, "ssh", "-G", "--", alias)
	if err != nil {
		return fmt.Errorf("ssh -G %s failed; check the OpenSSH configuration", alias)
	}
	program, _, _ := strings.Cut(proxyCommand(out), " --config-dir ")
	if (program != binary && program != "longarm") || !scopedRoute(string(out), worker, dir) {
		return fmt.Errorf("%s does not match the selected Longarm client, worker and host key policy; check ssh -G %s and set up the alias with Fleet S", alias, alias)
	}
	return nil
}
