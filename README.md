# `terraform-provider-cr1000`

OpenTofu provider for the configuration of Verizon's CR1000A and CR1000B Fios
routers, through the API their web interface uses.

The documentation for the provider and each of its resources is in
[`docs/`](docs/).

## Requirements

- [OpenTofu](https://opentofu.org) 1.11 or later, the first release with
  write-only attributes. Tested with 1.13.
- The router's administrator password.

## Installation

The provider is on no public registry. Builds are served from the mirror at
`https://opentofu.regulad.xyz/`, under the address
`registry.opentofu.org/regulad/cr1000`; see [`docs/index.md`](docs/index.md)
for the CLI configuration that reaches it.

## Development

Requires Go (the version in [`go.mod`](go.mod)), OpenTofu, `jq`, and
`golangci-lint`.

| Command              | What it does                                                                         |
| -------------------- | ------------------------------------------------------------------------------------ |
| `make build`         | Builds the provider                                                                  |
| `make test`          | Runs the unit tests                                                                  |
| `make testacc`       | Also runs the resource tests, which drive OpenTofu                                   |
| `make lint`          | Lints the Go with `golangci-lint`                                                    |
| `make generate`      | Formats the examples and regenerates `docs/` from them, `templates/` and the schema  |
| `make docs-validate` | Checks `docs/` with tfplugindocs                                                     |

The docs are generated from the schema as OpenTofu reports it
([`tools/docs.sh`](tools/docs.sh)), so no Terraform binary is needed.

## LLM usage

<!--AI_USAGE_DISCLOSED-->
Anthropic's Claude Code using the model Claude Opus 5.5 was used to accelerate
the iteration of this project.

## License

Free software, under the Mozilla Public License, version 2.0
([`LICENSE`](LICENSE)).
