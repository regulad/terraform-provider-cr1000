# Agent notes for `regulad/terraform-provider-cr1000`

An OpenTofu provider for the configuration of Verizon's CR1000A and CR1000B
Fios routers, written for `regulad/homelab`'s CR1000B. It drives the API the
router's web interface uses, which Verizon doesn't document.
[README.md](README.md) says how to install and build it.

## Scope

- **Goal:** everything the web interface's settings pages edit, as resources
  that import a router's existing configuration, for 0.1.0 as Parker decided:
  Wi-Fi, parental controls, schedules, the firewall and its rules, DHCP, DNS,
  IPv6, routing, the network connections and the system settings. Settings
  that are off are tracked too, so that parental controls and schedules stay
  off and the Wi-Fi settings stay as declared.
- **Devices:** the CR1000A and the CR1000B, which share one web API. The
  README lists the models and firmware a release supports.
- **`cr1000-pinholes`** (`cmd/cr1000-pinholes`), as Parker decided: a
  command that moves the router's IPv6 pinholes into its current delegated
  prefix between applies, which the router never does itself. It runs once
  per call, under a timer, as a container image `docker-publish.yml` builds.
- **Non-goals:** anything that isn't configuration (firmware uploads,
  configuration backups and restores, diagnostics, logs, reboots), the
  CE1000A extenders, and Verizon's routers with the other web API, such as
  the CHR30A.
- **Secrets are write-only attributes:** the administrator password, Wi-Fi
  passphrases and MoCA passwords never reach state. That takes OpenTofu 1.11
  or later.

## The router's API

- **Which API a router has:** a CR1000A or CR1000B answers
  `GET /loginStatus.cgi` with JSON holding a `loginToken`, and
  `GET /CRSP/open/getLoginToken` with 404. A CHR30A answers the second with
  405.
- **Pages:** `GET /cgi/cgi_<page>.js` returns a script of
  `addROD("<key>", <value>);` and `addCfg("<key>", "<enc>", "<value>");`
  calls, readable only after sign-in. The interface evaluates it as JavaScript, so a few ROD
  values are JavaScript rather than JSON: `cgi_scheduler.js`'s `szLocalTime`
  is a single-quoted string, and `cgi_wifi_wps.js` has `parseInt(" ", 10)`.
  The client reads such a value as a string (`readROD` in
  `internal/client/page.go`).
- **`enc` is the name a setting is posted under,** not its encoding: a save
  posts each changed key as `<enc>=<value>`, with the name from the latest
  load of a page that holds the key. Names differ per load and per page, so
  a client reads a page again before each write to it.
- **The router never moves an address when the prefix Verizon delegates
  changes,** as a static analysis of the CR1000A 3.6.0.2_BD firmware (the
  CR1000B's codebase) shows. A pinhole is stored as text (`UI_pinholeRule`'s
  `privateIP`, copied to UCI `pinhole`), and nothing that runs on a prefix
  change rewrites it. `arc_firewallv6` opens every current GUA of the device
  whose address list contains the stored address as a substring, and once the
  old address is gone, only the stale literal. Static IPv6 routes are kept as
  stored too. The IPv6 DMZ, keyed by MAC, and the router's AAAA records follow
  a change.
- **The router answers a save with nothing a client can read,** and the
  interface never reads the answer. A client reads the page again to see what took,
  after waiting as the page does.
- **Writes** go to `db.cgi`, for rules such as `forwardrule` and
  `pinholerule`, and to `apply_abstract.cgi`, for settings such as local DNS.
- **Pages carry secrets:** `cgi_net_connections.js` holds the MoCA
  passwords, and the Wi-Fi pages likely hold their passphrases. Never log a
  page's body, nor print one while investigating.
- **TLS:** the router's certificate names `mynetworksettings.com` and is
  signed by Verizon's own root CA. Verify it against that CA under that name,
  whatever address the router is reached at; never turn verification off.
- **One session at a time, and a refusal says why.** `POST /login.cgi`
  refuses a sign-in with 403 and a JSON body whose `flag` gives the reason,
  as the router's own login page (its `updateLoginInfo`) reads it: 1 a wrong
  password, 2 too many sessions, 7 locked after five wrong passwords, with
  `timeout` the seconds left locked. A plain `GET /login.cgi` answers the same
  body without signing in. System Settings' "Number of concurrent sessions
  that can be logged into the router" (`session_max`, 1 to 10, 10 by default)
  sets the limit; at 1, a sign-in is refused with flag 2 while another
  session is open. A session expires after `loginStatus.cgi`'s `expires`
  seconds (600) idle. A client reports the flag, never a bare 403.
- **A client signs out when it is done,** as the router's page does: within
  the session, `POST /logout.cgi` with `token`, the token `loginStatus.cgi`
  answers. Otherwise, its session holds one of the router's slots until it
  expires.
- **The sign-in hashes as the router's login page does** (`login_encode` and
  `ArcMD5` in its bundle): `luci_username` is `ArcMD5("admin")`, and
  `luci_password` is SHA-512 of `loginToken` followed by `ArcMD5(password)`,
  with the token as `loginStatus.cgi` sends it, 32 lowercase hexadecimal
  characters. `ArcMD5` is SHA-512 of MD5's lowercase hexadecimal digest.

## Resources

- **A resource reproduces a page's own save:** the same `action`,
  `action_params`, keys and wait as the interface's `subForm` or
  `subDBForm` call, which the page specifications cite from the interface's
  webpack bundle. Only changed keys are sent, as the interface's `diffCfg`
  does.
- **`singleton[M]`** (`internal/provider/singleton.go`) is every resource of
  which a router has one: a settings page, or a rule table. Creating it
  adopts the router's settings and writes what the plan changes; destroying
  it only removes it from state; import takes any ID. It signs in once per
  operation and always signs out, reads back after writing, and names any
  planned value the router didn't take.
- **Settings are Optional and Computed:** one left unset stays as the router
  has it.
- **A rule table is owned whole:** a map keyed by name where the interface
  requires unique names, or else a set, so that `{}` keeps the
  router without any: that is how parental controls and schedules stay off.
  Router-assigned IDs never appear in configuration; tables reference one
  another by name, resolved at apply.
- **An address in the delegated prefix is named relative to it**
  (`relative_ipv6.go`): a subnet ID and an interface ID, which the provider
  composes with the prefix the router holds at each apply and reads back as
  such, so that neither configuration nor state holds an address that
  rotates. `cr1000_pinholes` takes it; a literal address inside the prefix is
  refused.
- **Secrets are write-only** (`<name>_wo`, written when `<name>_wo_version`
  changes), and are compared with the router's value first, so that an
  unchanged one isn't rewritten.
- **Files:** `<name>_resource.go` per resource, listed in its menu's
  `resources_<menu>.go`.

## Tests

- **Each resource's test drives OpenTofu** through terraform-plugin-testing,
  against `internal/fakerouter`: a TLS server that serves data pages with a
  fresh field name per load, signs sessions in and out, and records each
  form and `db.cgi` request. A test fails if it leaves a session signed in.
  The tests use `tofu` from `TF_ACC_TERRAFORM_PATH` or `PATH`, and skip
  without it, so that terraform-plugin-testing never downloads Terraform.
- **`TestLiveSession`** signs in to a real router and out again, with
  `CR1000_LIVE=1`, `CR1000_URL` and `CR1000_PASSWORD`.
- **A Bash hook in Parker's sessions refuses a command whose text holds a
  path ending in `/terraform`,** such as the import
  `github.com/hashicorp/terraform-plugin-testing/terraform` in a heredoc:
  write Go files with an editor tool, and import that package as `tfstate`.

## Prior art

- **`Brishen/verizon_router_client`** at `a72e09fb`, MIT: Python, signs in
  (`luci_password` in `cr1000a.py`), parses the pages, and writes port
  forwards, pinholes, and local DNS. The provider's client is a Go port of it.
- **`sohampatwardhan/cr1000a-mcp`** at `eb71bb69`, MIT: its
  `docs/endpoints.md` lists every page and action the web interface's
  scripts name, with the shapes it read from a CR1000A at firmware
  3.6.0.5_BD.
- `skircr115/ha-verizonFiOS`, MIT, reads the same API for Home Assistant.
- **A ported file names the upstream file and function it ports** in its
  comments, and the project keeps the upstream's notice in
  `licenses/<project>-LICENSE.txt`, byte for byte as published.
- **`verizon_router_client` is the test oracle:** run against the same router,
  or on the same page, the port must decode the same values.

## License

MPL-2.0, as Parker decided, in place of his usual AGPL-3.0-or-later. Each
source file opens with `SPDX-License-Identifier: MPL-2.0`. Ported code keeps
its upstream's MIT notice in `licenses/`, as the prior art above says.

## Layout

Go keeps code in packages at the module's root and under `internal/`, not in
`src/`.

- `cmd/cr1000-pinholes/`: the pinhole command, around
  `provider.FollowDelegatedPrefix` (`internal/provider/pinholes_follow.go`),
  which sends the update `cr1000_pinholes` would. `Dockerfile` builds its
  image, which `docker-publish.yml` publishes to
  `ghcr.io/regulad/cr1000-pinholes` for each release tag.
- `main.go` serves the provider under the address `provider.Address`,
  `registry.opentofu.org/regulad/cr1000`.
- `internal/client/`: the router's API client.
- `internal/fakerouter/`: the fake router the resource tests run against.
- `internal/provider/`: the provider, its resources and its data sources.
- `templates/` and `examples/` are the inputs from which tfplugindocs
  writes `docs/`, through `make generate`. Never edit `docs/` by hand.
- `tools/` is a module of its own, so that the dependencies of tfplugindocs
  stay out of the provider's `go.mod`. `tools/docs.sh` builds the provider and
  feeds tfplugindocs the schema `tofu providers schema -json` reports.
- In the root because their tools read them there: `go.mod` and `go.sum`,
  `GNUmakefile`, `.golangci.yml` (golangci-lint), `.pre-commit-config.yaml`
  and `git-conventional-commits.yaml` (pre-commit and the conventional-commits
  hook), and `terraform-registry-manifest.json`, the plugin protocol's
  manifest.

## Commands

`make build`, `make test`, `make testacc`, `make lint`, `make generate` and
`make docs-validate`, as the README's table describes.

## Releases

- **Semantic Versioning:** configurations program against the provider's
  schema, so a breaking change to it takes a major version.
- A release is a `v<version>` tag on `master`, with its entry in
  `CHANGELOG.md`. `regulad/opentofu-registry` builds it once its
  `providers.toml` names the version and the tag's commit, and serves it at
  `https://opentofu.regulad.xyz/`.

## Commits

Conventional Commits. The usual scopes: `client` for the router's API
client, `provider`, a resource's or data source's name without the `cr1000_`
prefix, `docs`, `ci`, `deps`, `readme` and `agents` for this file.
