# Future work

Shipped in the first slice: `hub setup` (apt + systemd + Azure NSG + local admin
enrollment), `hub status|panel|panel-access|backup`, `worker add` (SSH or local; system or
user service), `worker ls`, `status`, dashboard (Fleet/Jobs/Hub), embedded skill.

- **After Longarm's next release: adopt upstream #172 (P1, M)**: upstream
  fixed #165/#166/#168 (merged, not yet released). Behaviour change: an admin
  panel login named like a Longarm user no longer approves `/link` as that
  user, and `longarm-hub user add` refuses one; a user makes a role-user panel
  login from one of their devices with `longarm panel-login [--reset]`
  (refused while an admin login of that name exists). Then:
  `LinkApprover`/`LaterDeviceHint` and `peer add`'s `link-client` name
  `longarm panel-login` instead of `hub panel-user <user>`; drop "the panel
  login cannot be added later" from `user self --panel` (flag help, review
  warning); `hub panel-user` refuses a Longarm user's name up front; drop "the
  URL longarm login prints is wrong" (it now prints the loopback URL plus an
  `ssh -L` hint, which works with `hub panel`'s tunnel); show `longarmd
  doctor`'s macOS `ProcessType` warning in `fleet`; bump "Verified against".
  Document the migration for hubs that relied on a same-named admin login
  (add another admin login, remove the old one, `longarm panel-login`).
- **Hub settings kept on the hub host (P3, M)**: `hub share` copies the hub
  entry to each operator machine, so `hub panel-access` on one leaves the
  others stale until shared again. Keep the entry (minus machine-local
  fields) in a file on the hub host and let `hub status` / the dashboard
  refresh from it.
- **Hub VM in the dashboard (P3, S)**: `hub vm` exists (status/start/stop/
  restart/delete); add Hub-tab actions and show the cost estimate there.
- **"Create a dedicated hub VM" in the hub setup wizard (P3, L)**: automate a
  dedicated small VM (B1ms Ubuntu LTS, free DNS label via
  `--public-ip-address-dns-name`, SSH key, host-key fingerprint fetched with
  `az vm run-command` before the first SSH). Reuse the shape of lazyclash's
  `vps create` (quote → preview digest → apply → resume). Same machinery later
  for ephemeral cloud workers.
- **minisign verification of Longarm binaries (P2, S)**: SHA256SUMS is fetched
  from the same GitHub release; pin the release public key (built into
  longarmd, not published in the repo) and check `.minisig` with name+version
  in the trusted comment. → [backlog](backlog/minisign-verification.md)
- **Private-network hub mode, end to end (P2, M)**: the plan supports
  `--mode private --address <tailnet-ip>`; add a guided choice of a tailnet
  machine, skip the cloud firewall, and document moving a hub (CA import).
- **Existing / public hub mode (P2, L)**: today every flow assumes a hub we
  operate over SSH (admin join codes, `hub.toml`, panel). Add `hub use <url>`
  (config mode `existing`, CA pinned from the hub), enroll this machine with
  `longarm login` and workers as owned workers via `longarmd login` (approve at
  `/link`), and hide hub-host actions (setup, panel-user, panel-access, backup,
  vm). Document the trust model first: the hub operator sees job metadata and,
  by default (`[hub] remote_jobs = "control"`), can kill jobs and read logs;
  offer `[access] hub_job_details = false` and `[update] disabled = true`.
- **Sign-in providers for the public panel (P3, M)**: `hub panel-access public`
  uses password + TOTP only. Add an optional `[auth.google]` / `[auth.microsoft]`
  block: guide creating the OAuth client (redirect URI
  `<public_url>/auth/callback/<provider>`), pass the client secret over stdin to
  a root:longarm-hub 0640 file, set `admins` / `allowed`.
- **`user self` on a later device (P3, S)**: `user self` still refuses a user
  with a device and prints the manual steps; reuse `peer add`'s `link-client`
  step (local `longarm login <hub> --ca-fingerprint`, approve at `/link`).
- **Review shows an owned worker as "fleet worker" (P3, S)**: `peer add` /
  `worker add` on a machine that is already enrolled as a user's owned worker
  (all steps skip) still summarise `ownership: fleet worker … every user may
  use it`. Read the node's owner from the hub and say "already owned by U".
- **Host picker without git forges (P3, S)**: the worker/peer wizard and
  completion list every `~/.ssh/config` Host, including `github.com`,
  `gitlab.com` and aliases whose HostName is one; hide those (and
  `longarm-<worker>` aliases, which are Longarm's own sshd).
- **A reachable `/link` URL from `longarm login` (P3, S)**: mostly solved
  upstream by #172 (see the P1 item above); keep only if `public_url` from
  `hub panel-access` still helps. The hub prints
  `public_url` + `/link`, else the gRPC host with the HTTP port, which fails
  for a loopback panel. Evaluate setting `public_url` from `hub panel-access`
  (tailnet/public); check what else it changes (install URLs, tailnet config).
- **Pin `[access]` and end-to-end trust on owned workers (P2, M)**: after
  `worker add --owner`, offer to write `[access] owners/users` (and
  `hub_job_details = false`) into `longarmd.toml`, `longarmd trust add-user`
  with the owner's key, and restart; refuse to pin a user this machine's
  certificate does not act as (it would lock you out).
- **Lost admin device (P2, S)**: the dashboard revokes workers (`X`); still
  missing a guided "lost admin device" flow (mint an admin code on the hub
  over SSH, enroll a new device, revoke the old one).
- **Drain / undrain in the dashboard (P2, S)**: the panel can drain a worker
  (`longarm admin drain|undrain`, admins); add the drain state to
  `longarm.Node` (upstream shows `draining` in `worker ls`) and a Fleet
  action, e.g. before a revoke or maintenance.
- **Rename and labels in the dashboard (P3, S)**: a form over `longarm worker
  rename` / `longarm worker label` (owner or admin), as the panel offers.
  Panel features deliberately left to the web: users/tenants/teams, join-code
  lists, toolchain profiles, audit, traffic and metric history.
- **`hub uninstall` and `worker remove` (P2, M)**: stop/disable, `longarm worker
  remove`, delete only `lazylongarm-*` NSG rules, offer data deletion only
  after a backup.
- **Ephemeral cloud workers (P3, L)**: cloud-init/`--service user` bootstrap with
  short TTL codes, `longarmd leave` + destroy; separate "disposable" hub or
  labels. Colab is done (`worker colab`); its shape is the template.
  → [backlog](backlog/ephemeral-cloud-workers.md)
- **Port forwards, follow-ups (P3, S)**: `forward` and the Ports tab are in
  (preflight, `[[forwards]]` profiles, ad-hoc forwards). Still open: `longarm
  link ls` (worker-to-worker links) in the Ports tab, and Web preview if
  upstream #159 lands. (`forward up` at login is in: `daemon install`.)
- **Client daemon follow-ups (P3, S)**: show the daemon line and an
  install/restart action in the dashboard; offer `daemon install` as an
  optional step of `hub setup` / `user self` instead of only a tip.
- **Localhost domains for forwards (P3, M)**: `http://grafana.localhost:<port>`
  instead of remembering which port is which, from a built-in Host-routing
  proxy over the forwards (no Traefik). → [backlog](backlog/localhost-domains.md)
- **Non-apt hub hosts (P3, M)**: bare `longarm-hub-linux-*` + the upstream
  unit; dnf repo for Fedora/RHEL.
- **Import hosts from other inventories (P3, S)**: read `dev fleet config show` /
  `remotes.toml` + `remotes.d/`, hc/herdr machine lists, and a dotfiles fleet
  inventory as picker suggestions; never copy their schemas.
- **Companion tab in the dashboard (P3, M)**: the `companion status` matrix
  (hc / herdr / dotfiles / ferry per machine) with the `R`/`D` actions and a
  bulk "register all missing"; the `[[companions.ferry.jobs]]` list with
  `ferry status --json` from both sides.
- **Pin ferry (P3, S)**: default `[companions.ferry] install` to a tagged
  release (`git+…/ferry@vX.Y.Z`) once ferry publishes tags, and show "update
  available" in `companion status`.
- **Suggest ferry when longarm refuses a relayed copy (P3, S)**: a dashboard
  or `job run` hint when `longarm cp/put/get` exits 75 over a relayed path,
  pointing at `companion ferry pair` (only for machines with ferry set up).
- **Longarm transport in the dashboard (P3, S)**: let the Fleet tab's `R`
  choose `ssh` or `longarm` (`companion remotes --transport longarm`), and
  `--all` include hub workers lazylongarm does not manage (`longarm ls --json`).
- **Dotfiles prompt wizard (P4, M)**: read the `prompt*Once` calls from the
  repository's `.chezmoi.toml.tmpl` and offer them as a form that writes a
  preset; `ask` mode (chezmoi's own prompts) covers this today. It would also
  catch preset keys written as variable names instead of question texts
  (chezmoi silently ignores those).
- **Companions on workers, not just here (P3, M)**: register fleet machines in
  hc/herdr *on* a worker (mesh), e.g. `companion remotes --on <machine>`.
- **Privileged steps on workers (P3, M)**: jobs run as the longarmd service
  account without a TTY, so `sudo` fails and Longarm never elevates (Windows
  has upstream admin workers; Linux/macOS have nothing). Offer a helper that
  tries `sudo -n` through `longarm exec` and falls back to an attach session
  where the human types the password (the handoff the setup flows already do
  over SSH), and an opt-in `worker add` step that writes a reviewed sudoers
  allowlist for the service account. Never pipe a password to an agent.
- **Worker posture check (P2, M)**: one `longarm exec` probe per worker,
  shown by `status --doctor` (or a `lazylongarm audit`): the account jobs run
  as, isolation mode, system vs user service; root-equivalent groups
  (`docker`, `lxd`, `libvirt`, `disk`) and `sudo -n`; sensitive files that
  account can read (`~/.ssh`, cloud and `gh` credentials, agent tokens,
  `~/.config/longarm` from `peer add`); fleet vs owned, owner, shares,
  `[access]`, end-to-end trust; several Longarm config/data dirs on one
  machine. Flag the combination "client certificate + root-equivalent" (one
  compromised job reaches the whole fleet). `peer add` already warns using
  the probe's groups (`Facts.RootEquivalent`).
- **Multi-hub profiles (P4, M)**: one machine in a personal and a team hub:
  `--profile` mapping to `LONGARM_CONFIG_DIR` for the client side and a second
  `longarmd service install --name … --data-dir … --listen …` (under another
  OS account) for the worker side, with a hub switcher in the dashboard.
  Unclear how useful it is, and hard to test with a single hub; revisit when
  a second hub exists.
- **GPU column in the Fleet tab (P3, S)**: Longarm's metrics stop at CPU and
  memory (GPU scheduling is an upstream non-goal). Poll `longarm exec <w> --
  nvidia-smi --query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu
  --format=csv,noheader,nounits` on workers that have it (slowly, cached) and
  show utilization / VRAM; offer to set a `gpu=<model>` label from it.
- **HTTPS bridge for Anthropic-hosted Claude sessions (P3, L)**: remote MCP
  connector in front of the hub. → [backlog](backlog/https-bridge.md)
- **Authenticated MCP gateway on a trusted LAN (P4, M)**: `longarm mcp` behind
  TLS + auth with a narrowed tool set and its own non-admin identity, for
  agents that should not hold a client certificate (devcontainers, CI,
  throwaway VMs). → [backlog](backlog/https-bridge.md#lan-variant)
- **Config comment preservation (P3, S)**: the config is app-written today;
  copy lazyclash `preserve.go` if users start hand-editing it.
- **Mouse support in the dashboard (P4, S)**: pure layout → hit map, as in lazyclash.

Upstream issues worth filing (Longarm): `longarm skill print [reference]` /
`--skill` to stdout (herdr/lazyclash style, lets a stub skill defer to the
binary; low priority since copies already auto-refresh per release);
`longarmd join --code-stdin` and `longarm join --code-stdin` (`peer add`
and `hub setup` must put the client code on argv);
`longarm forward --list --json` (we parse the text table; `--list` has no
machine-readable form and no feature name); `speedtest` missing from `cliFeatures`; `.deb` asset names differ from the docs
(`longarm-linux-amd64.deb` vs `longarm_<v>_<arch>.deb`). Already filed: #159
(web previews), #160 (XDG), #161 (worker completion for `ssh`, `desktop`,
`speedtest`, `cp`, `agent-sessions`, `handoff`), #162 (count more coding
agents than Claude Code / Copilot CLI), #163 (GPU metrics, visibility only),
#164 (`longarm ssh` sets no `SSH_*` / `LONGARM_WORKER`, prompts look local).
