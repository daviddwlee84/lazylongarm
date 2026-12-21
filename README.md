# lazylongarm

A keyboard-first console and setup wizard for [Longarm](https://github.com/lubobill1990/longarm)
fleets: install a `longarm-hub` on any SSH-reachable Debian/Ubuntu machine,
enroll this machine, turn SSH hosts (or this machine) into workers, and watch
workers and jobs in a lazygit-style dashboard.

Longarm itself has no SSH bootstrap and no TUI; lazylongarm adds both on top
of Longarm's stable CLI contract (`--json` output, exit codes, feature names).
It never reads Longarm's internal files or daemon API, never stores join codes
or passwords, and hands ssh/sudo prompts to your real terminal.

Docs: <https://daviddwlee84.github.io/lazylongarm/>, including
[why you would use it instead of plain `longarm`](https://daviddwlee84.github.io/lazylongarm/why/).

> Status: early (v0.1). Verified against Longarm v0.1.42 with a macOS client,
> an Ubuntu 24.04 hub on Azure and Linux + macOS workers.

## Install

macOS and Linux, amd64 and arm64 (lazylongarm drives the local `sh` and
OpenSSH, so Windows is not supported).

```sh
# Homebrew (macOS, Linux): installs bash/zsh completion too
brew install daviddwlee84/tap/lazylongarm

# Go 1.25+ (installs into $GOBIN, or $(go env GOPATH)/bin)
go install github.com/daviddwlee84/lazylongarm/cmd/lazylongarm@latest

# or a prebuilt archive from https://github.com/daviddwlee84/lazylongarm/releases
#   lazylongarm_<version>_<darwin|linux>_<amd64|arm64>.tar.gz  (+ checksums.txt)
tar -xzf lazylongarm_*_$(uname -s | tr A-Z a-z)_*.tar.gz lazylongarm && install -m 0755 lazylongarm ~/.local/bin/

lazylongarm upgrade --check     # later: lazylongarm upgrade
```

**Shell completion** completes commands, flags, SSH hosts from `~/.ssh/config`
(`worker add <TAB>`), hub ids (`--hub <TAB>`) and fleet machines
(`companion dotfiles <TAB>`). Homebrew sets it up; with `go install` or an
archive (which ships the scripts under `completions/`), install it once:

```sh
# zsh: any directory on $fpath, added before compinit (oh-my-zsh: before it is sourced)
mkdir -p ~/.zfunc && lazylongarm completion zsh > ~/.zfunc/_lazylongarm
#   in ~/.zshrc:  fpath+=~/.zfunc
# bash (needs bash-completion)
mkdir -p ~/.local/share/bash-completion/completions
lazylongarm completion bash > ~/.local/share/bash-completion/completions/lazylongarm
# fish
lazylongarm completion fish > ~/.config/fish/completions/lazylongarm.fish
```

Regenerate after `lazylongarm upgrade` to pick up new commands.

**Requirements**: an OpenSSH client and key-based access to the machines you
manage; for `hub setup`, a Debian/Ubuntu host with systemd and `sudo`; the
Azure CLI (`az`, logged in) only for the optional NSG and `hub vm` features.
lazylongarm installs Longarm itself (official apt repository on the hub,
verified release binaries elsewhere).

## Build from source

```sh
go build -o bin/lazylongarm ./cmd/lazylongarm
```

## Quick start

```sh
bin/lazylongarm hub setup      # wizard: pick an SSH host, review the plan, apply
bin/lazylongarm worker add     # wizard: pick an SSH host or this machine
bin/lazylongarm peer add       # the same, and the machine's longarm can dispatch too
bin/lazylongarm                # dashboard: Fleet · Jobs · Hub · Ports · Users
bin/lazylongarm hub panel      # Longarm's web panel through an SSH tunnel
bin/lazylongarm hub panel-access tailnet   # optional: panel on your tailnet (or public HTTPS)
```

Every mutating command builds a **plan** first. The Review screen shows the
exact upstream commands, files and ports (`#` = runs as root); nothing changes
until you choose Apply. The same plan is printed by `--dry-run` (`--json` for
machines), and scripts pass `--yes`. Reruns re-check every step and skip what
is already in place; the journal lives in `$XDG_STATE_HOME/lazylongarm/ops/`.

### What `hub setup` does (Debian/Ubuntu host)

1. Adds the official apt repository (signing key fingerprint verified) and
   installs `longarm-hub` (user `longarm-hub`, `longarm-hub.service`).
2. Writes `/etc/longarm-hub/hub.toml` (gRPC + relay on 7443/tcp+udp, STUN on
   7444/udp, panel on 127.0.0.1:7480, `[tailnet] provider = "none"`); a
   rerun that changes it restarts the hub.
3. Runs `longarm-hub bootstrap` **as the service user** (CA + one-time admin
   code), enables the service and waits for `/healthz`.
4. Checks listeners (hub ports up, previously listening sockets untouched).
5. Optionally opens the ports in the VM's Azure NSG (`az`, rules named
   `lazylongarm-*`), then dials the hub from this machine.
6. Installs `longarm` + `longarmd` into `~/.local/bin` (verified against the
   release's `SHA256SUMS`) and joins this machine as the hub's admin client.

### What `worker add` does

1. Installs verified `longarmd`/`longarm` for the machine's OS/arch into its
   `~/.local/bin`; a binary whose sha256 already matches the release's
   `SHA256SUMS` is left alone. `--fetch` picks how they get there:
   - `auto` (default): the machine downloads them from GitHub itself (`curl`,
     else `wget`) and checks each against the sha256 this machine read from
     `SHA256SUMS`; only then is it renamed into place. On any download failure
     (no route, 10 s connect timeout, under 32 KiB/s for 20 s, checksum
     mismatch) this machine pushes them instead and says so.
   - `push`: this machine downloads and verifies them once (cached) and copies
     them over ssh stdin, for machines without GitHub access. The copy is
     checked (size + sha256) before the rename and fails after 60 s without
     progress, not after a fixed time.
   - `remote`: the machine downloads them, no fallback; a mismatch installs
     nothing.
2. Mints a 15-minute join code (`longarm admin join-code --role worker` +
   `admin approve` with an admin certificate, else an owner code from
   `longarm worker add`) and passes it to `longarmd join` **over ssh stdin**
   (never in the review, logs or config).
3. Installs the service (`longarmd service install --user <you>`; sudo is
   handed to your terminal when it needs a password) or starts a user process.
4. Waits until `longarm worker ls --json` reports it online, then runs
   `longarm exec <worker> -- uname -a`.

The machine's own `longarm` stays signed out, so a shell on it cannot dispatch.

### What `peer add` does

Everything `worker add` does (steps already in place are skipped, so it also
upgrades an existing worker), then:

1. Mints a 15-minute **client** code (`longarm admin join-code --role client
   --name <worker>-client`; needs an admin certificate, no approval) and runs
   `longarm join` on the machine with the code from ssh stdin.
2. Runs `longarm ls` there: a herdr or ssh session on the machine can now run
   `longarm exec|run` against the other workers.

The client is its own node (node names are unique on the hub). Jobs on the
machine run as the account that holds it, so any job there can dispatch to
every worker you can use; the review warns, louder for root-equivalent
accounts (`docker`/`lxd`/`libvirt`/`disk` group, passwordless sudo). Take it
back with `longarm admin revoke <worker>-client`.

## Client profiles

Use multiple accounts on one hub or switch between hubs. Sign in with
Longarm in a separate directory per client, then register those logins once.

```sh
lazylongarm profile discover
lazylongarm profile add personal --longarm-config-dir ~/.config/longarm
lazylongarm profile add work --longarm-config-dir ~/.config/longarm-work
lazylongarm profile ls
lazylongarm --profile work worker ls
lazylongarm --profile work
```

Press **H** in the dashboard. Use **i** to pick a local login or **a** to
enter a directory. Press **Enter** to switch just this dashboard. Reopen
**H** and press **D** to save the current default, or run
`lazylongarm profile use work`. Each dashboard keeps its own selection.
The header shows the profile, account, role and hub address.

## Commands

| Command | Purpose |
|---|---|
| `lazylongarm` | dashboard (TTY); help otherwise |
| `hub setup` | install/repair a hub (wizard, or `--host` + `--address`) |
| `hub status` | service, healthz, reachability, NSG rules, enrollment |
| `hub panel [--create-user NAME] [--tunnel]` | open the panel's tailnet/public URL (a tailnet one only when this machine is on that tailnet), else an SSH tunnel to the loopback panel (offers to create the first login) |
| `hub panel-user [NAME]` | create a web panel login (password + TOTP) |
| `hub panel-access [loopback\|tailnet\|public]` | reach the panel over SSH only, on your tailnet (installs Tailscale, `tailscale serve`), or on public HTTPS (Let's Encrypt) |
| `hub backup` | stop briefly, archive `/var/lib/longarm-hub` into the state dir (0600) |
| `hub share HOST [--targets] [--identity KEY]` | register this hub on another operator machine whose longarm is joined (pins the hub host key, authorizes its key on the hub host, imports, checks `hub status` there) |
| `hub import [--ssh-host H] \| --stdin` | register a hub here from this machine's longarm (or from `hub share`) |
| `hub vm status\|start\|stop\|restart\|delete` | the hub's Azure VM: power, size, traffic, cost estimate; reviewed lifecycle actions |
| `worker add [host] \| --local` | bootstrap a worker (wizard, or flags; `--fetch auto\|push\|remote`) |
| `peer add [host] \| --local` | a worker whose own longarm is also enrolled as a client (`--client-name`, `--client-user`) |
| `worker add HOST --reenroll --owner USER` | move a fleet worker to a Longarm user (new owner code, old node revoked, service restarted, labels kept) |
| `worker ls [--all]` | hub registry merged with machines lazylongarm manages (OWNER: a user, or `fleet`); revoked workers only with `--all` |
| `job run [worker] [-c LINE \| -- ARGV…] [--exec]` | submit a job (or a short `longarm exec`) after reviewing the exact command; bare: a form (worker or `auto`, mode, command line run with `sh -c`) |
| `worker colab add [name] [--gpu T4] [--high-mem] [--interactive]` | borrow a Google Colab VM as a temporary worker owned by you (Colab CLI; needs a positive compute-unit balance) |
| `worker colab ls` / `worker colab rm NAME` | Colab sessions joined with `provider=colab` workers and your balance; revoke a Colab worker and stop its VM |
| `user self USER [--device D]` | create your Longarm user and switch this machine to an admin certificate of it (old one backed up; panel login for `/link`) |
| `user invite USER [--out FILE]` | add a user and write an invite with install, join and worker steps; refuses while fleet workers exist |
| `user ls` / `user remove USER [--purge]` | users with device/worker counts and the fleet workers everyone may use; revoke a user's devices and workers |
| `companion status` | per machine: hc / herdr registration here, chezmoi dotfiles and ferry there |
| `companion orca` | [Set up, adopt, diagnose and reconnect Orca servers](docs/operating-guide.md#orca-servers) over loopback forwards (Fleet **O**) |
| `companion remotes [machine…] \| --all` | register fleet machines in hc and herdr on this computer (`--transport longarm`: as `longarm-<worker>`, keyless through Longarm) |
| `companion ssh-config [worker…] \| --all` | OpenSSH aliases `longarm-<worker>` through Longarm's mTLS channel, included from `~/.ssh/config` (`--remove` undoes it) |
| `companion dotfiles [machine…] \| --all` | bootstrap (or `--update`) chezmoi dotfiles on fleet machines |
| `companion ferry setup [machine…] \| --all` | install [ferry](https://github.com/daviddwlee84/ferry) and a backend CLI (BaiduPCS-Go, rclone, gh); the backend's own login runs in your terminal; machines without GitHub access get them copied from here (`--push`) |
| `companion ferry pair SENDER:PATH RECEIVER:PATH` | write the same ferry job on both machines (same ferry version required), so bulk data goes through a cloud relay, or rsync on a direct route, instead of the hub's relay |
| `forward start [WORKER [HOST:]PORT [LOCAL]] [--save NAME] [--open]` | forward a worker port to this machine after checks (worker online, local port free, something listening there; page title after); bare: a form. `--save` keeps it as a named profile |
| `forward ls` / `up [NAME…]` / `down NAME\|PORT…\|--all` / `rm NAME…` / `open NAME\|PORT` | saved profiles merged with running forwards; reopen every saved one; stop; forget; open in the browser |
| `forward edit NAME [--name N] [--worker W] [--remote R] [--local P] [--path P]` | rename or change a profile (bare: a form); a running forward is restarted when its worker or ports change, and put back if the new one cannot start |
| `daemon status` / `install [--no-forwards]` / `restart` / `uninstall` | the Longarm client daemon (it hosts forwards): show it; run it as a login service (launchd LaunchAgent / systemd user unit) that also reopens saved forwards at login; restart it (through the service when installed); remove the service |
| `status [--doctor]` | configured hubs, local client, `longarm doctor` |
| `skill sync` | Longarm's skill into `~/.agents/skills` + Claude symlinks; lazylongarm stub skill |
| `settings show \| path` | effective configuration and paths |
| `settings edit` | open the config in `$VISUAL`/`$EDITOR`; saved only once it parses and validates |
| `--skill`, `skill print` | bundled agent operating guide |
| `upgrade [--check]` | upgrade lazylongarm the way it was installed (release archive, go install, Homebrew) |

Global: `--config`, `--json` (never prompts; errors as a JSON envelope on
stderr), `--color auto|always|never`. Exit codes: 0 ok, 1 failure, 2 usage,
130 canceled.

## Files

| Path | Content |
|---|---|
| `$XDG_CONFIG_HOME/lazylongarm/config.toml` | hubs, managed targets, `[companions]` settings and `[[forwards]]` profiles (no secrets) |
| `$XDG_STATE_HOME/lazylongarm/ops/*.json` | per-operation journals (step statuses only) |
| `$XDG_CACHE_HOME/lazylongarm/releases/<tag>/` | verified Longarm release binaries |

XDG is used on macOS too. Longarm's own state stays where Longarm puts it
(`~/.config/longarm` for the client, `~/.longarm` for workers).

## Docs

- [docs/](docs/index.md) — operating guide, design, learning notes on the crypto/auth model
- [TODO.md](TODO.md) — future work; [pitfalls/](pitfalls/README.md) — known traps
- [CHANGELOG.md](CHANGELOG.md)

## License

MIT — see [LICENSE](LICENSE). lazylongarm is an independent tool built on
Longarm's public CLI contract and is not affiliated with the Longarm project.

## Development

```sh
go test ./... && go vet ./...
go build -o bin/lazylongarm ./cmd/lazylongarm && uv run scripts/pty_smoke.py
goreleaser release --snapshot --clean      # local release dry run
```

Releases: push a `vX.Y.Z` tag on `main`; CI reruns the tests and GoReleaser
creates a **draft** release (darwin/linux × amd64/arm64 + `checksums.txt`)
that is published after checking its assets.

Docs site (Zensical, English, `docs/` only). `.github/workflows/docs-check.yml`
builds and checks it on pull requests and publishes it to GitHub Pages from
`main`:

```sh
uv sync --locked --group docs
uv run --no-sync zensical build --strict && uv run --no-sync python scripts/check-docs-site.py
uv run --no-sync zensical serve --dev-addr 127.0.0.1:8000
```

The PTY smoke drives the real binary with fake `ssh`/`longarm` (isolated HOME,
XDG and PATH) and asserts that canceled wizards apply nothing.
