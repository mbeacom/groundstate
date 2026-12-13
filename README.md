# groundstate

> Own your Terraform state. Exit a hosted IaC control plane onto plain Azure primitives — and prove you can.

**Status:** private, pre-alpha. Docs-first. No code yet.

## Why

When a hosted Terraform control plane goes dark, teams that kept their state *and* their applies there cannot change production at all. The December 2026 HCP Terraform suspension (HCSEC-2026-64) made that concrete.

Vendor migration tools (Scalr `migrate.sh`, Spacelift `liftoff`, env0 Migration Wizard) all assume two things: the source API is reachable, and you are moving to *another vendor*. `groundstate` assumes neither.

- **Target is plain Azure** — `azurerm` backend on a hardened storage account, Entra workload identity federation, Key Vault, GitHub Actions / Azure DevOps pipelines. No intermediary SaaS.
- **Works when the source is gone** — reconstructs state from the live Azure estate when HCP Terraform state is unreachable.
- **Proves the exit** — every workspace ends at a zero-diff `terraform plan` on the target, producing evidence suitable for a third-party exit plan (DORA, interagency TPRM guidance).

## Layout

| Path | What |
| --- | --- |
| [`docs/playbook.md`](docs/playbook.md) | Manual runbook: get back to running Terraform on Azure without HCP Terraform. Ships before the tool. |
| [`docs/spec.md`](docs/spec.md) | Product + technical spec for the CLI. |
| [`docs/adr/`](docs/adr/) | Architecture decision records. |
| [`AGENTS.md`](AGENTS.md) | Context and conventions for coding agents (`CLAUDE.md` imports it). |
| [`SECURITY.md`](SECURITY.md) | Handling state and reporting vulnerabilities. |

## Non-goals (v1)

- Migrating to another hosted vendor (they already ship tools for that).
- Translating Sentinel policies (reported, not converted).
- HCP Terraform Stacks, run tasks, no-code modules.
