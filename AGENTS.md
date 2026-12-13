# Agent notes for `regulad/terraform-provider-cr1000`

An OpenTofu provider for the configuration of Verizon's CR1000A and CR1000B
Fios routers, written for `regulad/homelab`'s CR1000B. It drives the API the
router's web interface uses, which Verizon doesn't document.
[README.md](README.md) says how to install and build it.

## Scope

- **Goal:** the settings the web interface edits, as resources that import
  a router's existing configuration: port forwards, IPv6 pinholes and local
  DNS records first, then the rest of its settings pages, such as the
  firewall, DHCP, Wi-Fi and UPnP.
- **Devices:** the CR1000A and the CR1000B, which share one web API. The
  README lists the models and firmware a release supports.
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
  calls, readable only after sign-in.
- **Writes** go to `db.cgi`, for rules such as `forwardrule` and
  `pinholerule`, and to `apply_abstract.cgi`, for settings such as local DNS.
- **Pages carry secrets:** `cgi_net_connections.js` holds the MoCA
  passwords, and the Wi-Fi pages likely hold their passphrases. Never log a
  page's body, nor print one while investigating.
- **TLS:** the router's certificate names `mynetworksettings.com` and is
  signed by Verizon's own root CA. Verify it against that CA under that name,
  whatever address the router is reached at; never turn verification off.
- **One session:** `sohampatwardhan/cr1000a-mcp` reports that the router may
  keep one administrator session at a time, so the provider's sign-in can end
  a browser's.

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

- `main.go` serves the provider under the address `provider.Address`,
  `registry.opentofu.org/regulad/cr1000`.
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
