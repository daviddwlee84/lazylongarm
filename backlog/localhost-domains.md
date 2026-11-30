# Localhost domains for forwards

Status: idea. Priority P3.

`lazylongarm forward` names each long-lived forward (`[[forwards]]`), but the
browser still needs `127.0.0.1:<port>`, so people remember which port is which
service. A name-based URL fixes that: `http://grafana.localhost:7400/`.

## Shape

- A built-in reverse proxy (`net/http/httputil.ReverseProxy`) listens on one
  loopback port (e.g. `127.0.0.1:7400`, configurable) and routes by
  `Host: <name>.localhost` to the profile's local forward port. Upgrades
  (WebSocket) work with `ReverseProxy`; keep the original `Host` by default
  (`X-Forwarded-Host` too), with a per-profile `rewrite_host` switch.
- Only profiles get a domain (ad-hoc forwards have no name). Unknown hosts get a
  small index page listing the routes.
- `forward ls` and the Ports tab show the domain URL next to the port.

## Why not Traefik / Caddy

They are another daemon and dependency, and their value (TLS, ACME, service
discovery, middlewares) does not apply to loopback routing of a few named
ports. We would generate their config from `[[forwards]]` anyway.

## Open questions

- **Name resolution.** Chrome and Firefox resolve `*.localhost` to loopback
  themselves (RFC 6761). Safari, curl and most CLI tools use the system
  resolver, which on macOS does not resolve subdomains of `localhost`: they
  need `/etc/hosts` lines (root) or `curl --resolve`. Decide whether to offer
  an opt-in, reviewed `/etc/hosts` block (managed markers) or document the
  browser limitation only.
- **Port 80.** `http://grafana.localhost/` without a port needs a listener on
  :80; macOS lets unprivileged processes bind low ports, Linux does not
  (`net.ipv4.ip_unprivileged_port_start` or a capability). Default to a high
  port.
- **Who keeps it running.** Forwards live in the longarm daemon; the proxy
  needs its own long-running process: a launchd agent / systemd user unit
  (`lazylongarm forward serve`, installed by a reviewed step), or only while
  the dashboard is open. The first is what "type the name in the browser"
  needs.
- **Apps that build absolute URLs** from their configured root (Grafana
  `root_url`, some OAuth redirects) may redirect to the port URL; that still
  works, but the domain is lost. Note it in the docs.
- **Cookies.** All `*.localhost` sites are distinct origins, which is good
  (a cookie set by one service on `127.0.0.1` would otherwise be shared by
  every forwarded port).
