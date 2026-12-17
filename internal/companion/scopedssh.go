package companion

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// ScopedAlias leaves single-hub hosts alone. Never base the name on which
// hub happens to be the default: external SSH clients outlive the dashboard.
func ScopedAlias(hubID, worker string) string {
	if hubID == "" {
		return LongarmAlias(worker)
	}
	return LongarmAlias(hubID + "-" + worker)
}

// ScopeAliases changes only Host. HostKeyAlias is the name Longarm recorded
// in this hub's own known_hosts, not the new public SSH alias.
func ScopeAliases(data []byte, hubID, configDir string) ([]byte, error) {
	if hubID == "" {
		return data, nil
	}
	if ValidWorkerName(hubID) != nil || !filepath.IsAbs(configDir) {
		return nil, fmt.Errorf("invalid SSH hub id or client directory for %q", hubID)
	}
	lines := strings.Split(string(data), "\n")
	seen := map[string]bool{}
	for i, line := range lines {
		key, host := sshDirective(line)
		if key != "host" {
			continue
		}
		worker, ok := strings.CutPrefix(host, LongarmHostPrefix)
		if !ok || ValidWorkerName(worker) != nil || seen[strings.ToLower(host)] {
			return nil, fmt.Errorf("unexpected or duplicate Longarm Host %q", host)
		}
		seen[strings.ToLower(host)] = true
		lines[i] = strings.Replace(line, host, ScopedAlias(hubID, worker), 1)
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("no Longarm Host entries")
	}
	for host, block := range hostBlocks(data) {
		worker := strings.TrimPrefix(host, LongarmHostPrefix)
		if !scopedRoute(block, worker, configDir) {
			return nil, fmt.Errorf("%s does not use the expected Longarm client and host key settings for %s", host, hubID)
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}

// Recognize only Longarm's generated command form. Do not execute the command
// or accept a substring match against another program's arguments.
func scopedRoute(block, worker, dir string) bool {
	values := map[string]string{}
	for line := range strings.SplitSeq(block, "\n") {
		key, value := sshDirective(line)
		switch key {
		case "proxycommand", "hostkeyalias", "userknownhostsfile", "stricthostkeychecking":
			if _, dup := values[key]; dup {
				return false
			}
			values[key] = value
		}
	}
	if values["hostkeyalias"] != LongarmAlias(worker) || strings.Trim(values["userknownhostsfile"], `"`) != filepath.Join(dir, "known_hosts") || (values["stricthostkeychecking"] != "yes" && values["stricthostkeychecking"] != "true") {
		return false
	}
	binary, args, ok := strings.Cut(values["proxycommand"], " --config-dir ")
	if !ok || filepath.Base(binary) != "longarm" || strings.ContainsAny(binary, " \t") {
		return false
	}
	path, ok := strings.CutSuffix(args, " proxy "+worker)
	return ok && (path == dir || path == `"`+dir+`"` || path == "'"+dir+"'")
}

// AliasResolves returns false only for an unconfigured host. A conflicting
// route is not permission to replace or shadow another alias.
func (t Tools) AliasResolves(ctx context.Context, hubID, worker, dir string) (bool, error) {
	host := ScopedAlias(hubID, worker)
	out, err := t.Run(ctx, "ssh", "-G", "--", host)
	if err != nil {
		return false, fmt.Errorf("ssh -G %s: %w", host, err)
	}
	proxy := proxyCommand(out)
	if proxy == "" {
		for line := range strings.SplitSeq(string(out), "\n") {
			if key, value := sshDirective(line); key == "proxyjump" && value != "none" {
				return false, fmt.Errorf("%s already uses ProxyJump; check ssh -G %s", host, host)
			}
		}
		return false, nil
	}
	if (hubID == "" && ResolvesThroughLongarm(proxy, worker)) || (hubID != "" && scopedRoute(string(out), worker, dir)) {
		return true, nil
	}
	return false, fmt.Errorf("%s already resolves through a different SSH route; check ssh -G %s before continuing", host, host)
}

// CheckStoredAlias rejects collisions even when the file isn't included yet.
func CheckStoredAlias(data []byte, hubID, worker, dir string) (bool, error) {
	host := ScopedAlias(hubID, worker)
	count := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		if key, name := sshDirective(line); key == "host" && strings.EqualFold(host, name) {
			count++
		}
	}
	if count == 0 {
		return false, nil
	}
	block := hostBlocks(data)[host]
	if count == 1 && ((hubID != "" && scopedRoute(block, worker, dir)) || (hubID == "" && ResolvesThroughLongarm(proxyCommand([]byte(block)), worker))) {
		return true, nil
	}
	return false, fmt.Errorf("conflicting or ambiguous Host %s in the alias file; refusing to overwrite it", host)
}
