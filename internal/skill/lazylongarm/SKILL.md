---
name: lazylongarm
description: Set up and operate a Longarm fleet (longarm-hub, workers over SSH, jobs) with the lazylongarm CLI. Use when asked to install a Longarm hub, add a machine as a Longarm worker, check hub/worker health, or inspect Longarm jobs through lazylongarm.
---

# lazylongarm

lazylongarm wraps the Longarm CLI (`longarm`, `longarmd`, `longarm-hub`,
https://github.com/lubobill1990/longarm) with reviewed setup plans and a
dashboard. It never stores join codes or passwords; prompts (ssh login, sudo)
are handed to the real terminal, so **agents must use the non-interactive
forms below** and pass `--yes` only after showing the user the `--dry-run`
plan.

## Commands for agents

| Goal | Command |
|---|---|
| What is configured, is this machine enrolled | `lazylongarm status --json` (add `--doctor`) |
| Hub health (service, healthz, ports, NSG, enrollment) | `lazylongarm hub status --json` |
| Find local clients and list registered accounts offline | `lazylongarm profile discover --json`, `lazylongarm profile ls --json` |
| Check client directories, current and default hub (local only) | `lazylongarm hub list --json` |
| Preview saving a different default | `lazylongarm hub use <id> --dry-run --json` |
| Check SSH alias resolution without rewriting aliases | `lazylongarm companion ssh-config <worker> --check --json` |
| Check paired Orca servers | `lazylongarm --profile <profile> companion orca status --json` and `companion orca doctor <worker>`. Check `ready` before opening projects. Preview `setup` or `adopt` with `--dry-run`. Never print pairing links. |
| Preview a hub install | `lazylongarm hub setup --host <ssh-alias> --address <dns-or-ip> [--cloud azure\|none] --dry-run --json` |
| Apply it (after the user approved the plan) | same flags plus `--yes --json` |
| Preview adding a worker | `lazylongarm worker add <ssh-alias> [--name N] [--label k=v] [--service system\|user] --dry-run --json` |
| Apply it | same plus `--yes --json` |
| Preview a peer (worker + its own longarm as a client, so sessions there can dispatch) | `lazylongarm peer add <ssh-alias> [--client-name N] [--client-user U] --dry-run --json` (admin certificate needed; show the user the warnings) |
| Preview sharing the hub with another operator machine (its longarm joined; authorizes its SSH key on the hub host) | `lazylongarm hub share <ssh-alias> [--targets] [--identity <key path there>] [--no-authorize] --dry-run --json`; apply with `--yes --json` |
| Register the hub on this machine from its joined longarm | `lazylongarm hub import [--ssh-host <hub-alias>] --dry-run --json` |
| Workers (hub registry + managed machines) | `lazylongarm worker ls --json` |
| Preview borrowing a Colab VM as a worker (bills compute units until removed) | `lazylongarm worker colab add [name] [--gpu T4] --dry-run --json`; list `worker colab ls --json`; remove `worker colab rm <name> --yes --json` |
| Users, and the fleet workers every user may use | `lazylongarm user ls --json` |
| Preview making this machine an admin of your Longarm user | `lazylongarm user self <user> [--device D] --dry-run --json` (the first user separates users) |
| Preview moving a fleet worker to a user | `lazylongarm worker add <ssh-alias> --reenroll --owner <user> --dry-run --json` |
| Invite someone (writes a file with a one-time code; never paste it into chat) | `lazylongarm user invite <user> --out <file> --yes --json` (refuses while fleet workers exist) |
| hc / herdr registration, dotfiles and ferry per machine | `lazylongarm companion status --json` (`--no-remote` skips SSH) |
| Preview registering machines in hc/herdr here | `lazylongarm companion remotes <machine>… \| --all [--tool hc\|herdr] --dry-run --json` |
| Preview registering them through Longarm (keyless, no direct ssh) | `lazylongarm companion remotes <machine\|worker>… --transport longarm [--switch] --dry-run --json` |
| Preview `ssh longarm-<worker>` aliases | `lazylongarm companion ssh-config <worker>… [--include auto\|yes\|no] --dry-run --json` (`--remove` undoes) |
| Preview a dotfiles bootstrap / update | `lazylongarm companion dotfiles <machine>… \| --all [--repo R] [--bundle B] [--answers defaults\|<preset>] [--update] --dry-run --json` (default `ask` needs the user's terminal) |
| Preview installing ferry + a backend CLI (bulk transfers through a cloud relay) | `lazylongarm companion ferry setup <machine>… [--backend baidupcs\|rclone\|gh] --no-login --dry-run --json` (logins need the user's terminal; `--push` builds ferry here and copies it over SSH for machines that cannot reach GitHub, which also happens automatically when the remote install fails) |
| Preview a ferry job on a sender and a receiver (when `longarm cp` refuses a large relayed copy, exit 75) | `lazylongarm companion ferry pair <sender>:<path> <receiver>:<path> [--via baidupcs\|rclone\|ghrelease\|rsync] [--name N] --dry-run --json` (both sides need the same ferry: `setup <a> <b> --upgrade`; rsync only on a direct route) |
| Forward a worker port to this machine (checks first: worker online, local port free, something listening) | `lazylongarm forward start <worker> <[host:]port> [local-port] --dry-run --json`, then without `--dry-run`; it prints the URL. Add `--save <name>` only for a long-lived service the user wants kept |
| Forwards: saved profiles and running ones | `lazylongarm forward ls --json`; reopen saved ones `forward up --json`; stop `forward down <name\|port> --json` |
| Rename or change a saved forward | `lazylongarm forward edit <name> --name <new>` (or `--worker`, `--remote`, `--local`, `--path`; `--json`); restarts it when it runs |
| Client daemon (hosts forwards): running? login service? | `lazylongarm daemon status --json` |
| Preview keeping the client daemon running across reboots (and reopening saved forwards at login) | `lazylongarm daemon install --dry-run --json` (`--no-forwards`: daemon only); `daemon restart`, `daemon uninstall` |
| Effective config and paths | `lazylongarm settings show` (a human edits it with `settings edit`) |

Errors are a JSON envelope on stderr: `{"error":{"code","message","fix"?,"step"?}}`.
Codes: `usage` (exit 2), `ssh-auth-required` (ask the user to run
`ssh <host>` once), `sudo-password-required` (ask the user to run the command
in their terminal, or use `--service user`), `step-failed`, `step-unknown`
(inspect the host; rerun with `--force-resume` only after the user agrees),
`canceled` (exit 130).

## Finder (macOS)

- `mount doctor --json` checks local requirements. `mount ls --json` lists
  sessions. `mount open <worker> --path <absolute-directory> --dry-run --json`
  previews a read-only mount. Fleet `m` opens the form and `S` sets up SSH.
- NFS is read-only but visible to local users. Use `--backend webdav` for an
  authenticated loopback URL (Finder `⌘K`). `mount login <id>` belongs in the
  user’s private terminal, never a transcript. Do not collect the password.
- Only pass `--rw` for explicitly requested WebDAV edits. Profiles never
  imply write approval. `mount close <id>` or Finder Eject ends a session;
  check for pending writes with `mount ls`. Never purge recovery caches.

## Behaviour to rely on

- Use `--profile <name>` before the command, or `--hub <id>` for a single
  invocation. Explicit flags override `LAZYLONGARM_PROFILE`, then
  `LAZYLONGARM_HUB`, then `default_hub`. Only save a new default with
  explicit approval. Register a signed-in client with
  `profile add <name> --longarm-config-dir <dir>`. Use a distinct directory
  for each login, including accounts on the same hub. Switching clients
  never reassigns a worker.
- Multi-hub aliases are `longarm-<hub>-<worker>`; existing aliases do not
  follow a switch. `pending_manual` means put the Include before the first
  Host or Match and recheck. `--remove` affects the whole alias file and
  requires `--all-hubs` when multiple hubs are configured.

- Every apply is a plan of steps with Check → Apply → Verify. Rerunning the
  same command skips steps already in place; the journal is in
  `$XDG_STATE_HOME/lazylongarm/ops/`.
- Hub setup targets Debian/Ubuntu via the official apt repository and
  `longarm-hub.service`; the panel listens on 127.0.0.1:7480
  (`lazylongarm hub panel` tunnels it for a human). `lazylongarm hub
  panel-access tailnet|public|loopback` can add a tailnet URL (tailscale serve)
  or public HTTPS; never switch to public without the user's explicit consent.
  `hub panel` opens a tailnet URL only when this machine is on that tailnet,
  else it falls back to the tunnel (`--tunnel` forces it).
- Worker add installs verified release binaries in `~/.local/bin` (`--fetch
  auto`, the default: the machine downloads them from GitHub, checked against
  the SHA256SUMS lazylongarm fetched, else they are pushed over ssh; `push`
  for machines without GitHub access; `remote` without fallback), mints a
  15-minute join code (admin join code + approve for admins, else an owner
  code), passes it over ssh stdin, installs the service and waits until
  `longarm worker ls --json` shows it online. The machine's own `longarm`
  stays signed out.
- A worker that stays offline: run `ssh <host> ~/.local/bin/longarmd doctor`
  first. Approved at the hub but no `~/.longarm/tls/node.crt` on the machine
  means longarmd there cannot reach the hub (proxy/TUN, firewall, or a clock
  that is far off; the probe warns above two minutes). Do not re-join it.
- Users: the first user separates users, fleet workers stay usable by
  everyone, and admin certificates get nothing on other users' owned
  workers. Order: `user self` → `worker add --reenroll --owner` for each
  fleet worker → `user remove <old certificate>` (no `--purge`) →
  `user invite`. Ask the user before each step; `user remove --purge` deletes
  job records.
- Peer add does the same, then enrolls the machine's `longarm` as client
  `<worker>-client` (client join code over ssh stdin) and runs `longarm ls`
  there. Revoke with `longarm admin revoke <client node>`. `--client-user`
  defaults to your own user. When that user already has a device, the client
  step is `longarm login <hub> --ca-fingerprint <fp>` there plus an approval
  at the panel's `/link` (needs the user's terminal: with `--json` it stops
  with the exact command; tell the user to run it and approve at `/link` via
  `lazylongarm hub panel`). Never run a bare `longarm login` on a machine:
  without the hub it signs in to the hub built into the release.
- Colab workers are disposable: remove them when the work is done (`worker
  colab rm`), copy results off first (a reclaimed VM takes its jobs' output
  with it), and never use one as a network proxy (Colab forbids it).
- Companion setup never replaces another tool's state: machines already in hc
  or herdr, and dotfiles already set up, are skipped; dotfiles from a different
  repository are refused. The dotfiles bootstrap and `herdr machine add` may
  prompt, so let the user run the apply in their terminal.
- Backend logins for ferry (`BaiduPCS-Go login`, `rclone config`, `gh auth
  login`) are the user's: never ask for or relay their credentials. `ferry
  pair` never replaces an existing different job file and does not start a
  transfer unless `--service`; sending data to a cloud relay is the user's
  call, so show the plan first.
- For jobs, use Longarm directly (`longarm run|jobs|logs|kill --json`); its
  `--json` output and exit codes are the stable contract (docs/programs.md).
  `lazylongarm job run` is a form for humans (it hands the terminal to
  `longarm run`); agents call `longarm run` themselves.
- `worker ls` hides revoked workers (`--all` shows them; `--json` always
  lists them). The hub keeps revoked records for good; there is nothing to
  clean up.
