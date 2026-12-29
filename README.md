# groundstate

> Own your Terraform state. Exit a hosted IaC control plane onto plain Azure primitives — and prove you can.

**Status:** public, pre-alpha. Expect breaking changes. The M1 CLI works offline end to end: `discover → plan → target (check-only) → move | reconstruct → rewrite → verify`, on Terraform 1.13.3 and OpenTofu 1.13.11. HCP-mode discovery and provisioning (`target --apply`) are not built yet. To try it, follow [`docs/walkthrough.md`](docs/walkthrough.md).

This is a personal project. It is not affiliated with, endorsed by, or supported by my employer.

## Why

When a hosted Terraform control plane goes dark, teams that kept their state *and* their applies there cannot change production at all. The December 2026 HCP Terraform suspension (HCSEC-2026-64) made that concrete. HCP Terraform was restored on December 14, 2026, but the lesson stands: an exit plan you have never run is not an exit plan.

Vendor migration tools (Scalr `migrate.sh`, Spacelift `liftoff`, env0 Migration Wizard) all assume two things: the source API is reachable, and you are moving to *another vendor*. `groundstate` assumes neither.

- **Target is plain Azure** — `azurerm` backend on a hardened storage account, Entra workload identity federation, Key Vault, GitHub Actions / Azure DevOps pipelines. No intermediary SaaS.
- **Works when the source is gone** — reconstructs state from the live Azure estate when HCP Terraform state is unreachable.
- **Proves the exit** — every workspace ends at a zero-diff `terraform plan` on the target, producing evidence suitable for a third-party exit plan (DORA, interagency TPRM guidance).

## Install

There is no release until the first version tag is pushed. Check [Releases](https://github.com/mbeacom/groundstate/releases) and replace `vX.Y.Z` below. Name the version explicitly: every release is a pre-release for now, and GitHub's "latest" skips those.

With Go:

```bash
go install github.com/mbeacom/groundstate/cmd/groundstate@vX.Y.Z
```

Or download a binary for macOS, Linux or Windows:

```bash
gh release download vX.Y.Z --repo mbeacom/groundstate
```

Verify the download with [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) v3 or later before unpacking it:

```bash
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/mbeacom/groundstate/.github/workflows/release.yml@refs/tags/vX.Y.Z" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
shasum -a 256 --check --ignore-missing checksums.txt
```

The macOS binaries are not notarized, so macOS may block a copy downloaded in a browser.

## Layout

| Path | What |
| --- | --- |
| [`docs/walkthrough.md`](docs/walkthrough.md) | Hands-on test of the CLI in an Azure sandbox, from an HCP binding to `verified`. |
| [`docs/playbook.md`](docs/playbook.md) | Manual runbook: get back to running Terraform on Azure without HCP Terraform, with or without the CLI. |
| [`cmd/`](cmd/), [`internal/`](internal/) | The Go CLI. Layout in spec §6. |
| [`docs/spec.md`](docs/spec.md) | Product + technical spec for the CLI. |
| [`docs/releasing.md`](docs/releasing.md) | How to cut a release. |
| [`docs/adr/`](docs/adr/) | Architecture decision records. |
| [`AGENTS.md`](AGENTS.md) | Context and conventions for coding agents (`CLAUDE.md` imports it). |
| [`SECURITY.md`](SECURITY.md) | Handling state and reporting vulnerabilities. |

## Non-goals (v1)

- Migrating to another hosted vendor (they already ship tools for that).
- Translating Sentinel policies (reported, not converted).
- HCP Terraform Stacks, run tasks, no-code modules.

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
