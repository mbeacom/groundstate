# AGENTS.md — groundstate

## What this is

A public, pre-alpha Go CLI plus a manual playbook for exiting HCP Terraform onto plain Azure primitives (an `azurerm` backend, Entra workload identity federation, Key Vault, GH Actions/ADO). Read `README.md`, then `docs/playbook.md`, then `docs/spec.md`. `docs/walkthrough.md` runs the CLI end to end in a sandbox. This is a personal project, not affiliated with the owner's employer.

## Current phase

M1 (scope and status in `docs/spec.md` §8). M0 is merged. The M1 offline chain works end to end. HCP-mode `discover` is not built yet (HCP Terraform was restored on 2026-12-14, so it can now be built and tested), and `target --apply` (M2) waits on the ADR-0004 question in spec §9. Only ADRs 0001 and 0005 are accepted. 0002, 0003, 0004 and 0006–0009 are still `proposed`: code built on them must say so in its PR, and must not get ahead of a decision that hasn't been ratified.

## Decisions (adrkit, see ADR-0001)

- Before planning: `adr explain <path>` / `adr check <paths>` for every path you'll touch (or `/adr-context`). Treat `proposed` records as open questions, not settled.
- New significant decision → `/adr-draft` (or `adr new`). Status `proposed`, `provenance.authoredBy: agent-drafted`, with `affects` matchers. Never mark a record `accepted`; only @mbeacom ratifies.
- Never edit an accepted ADR to fit a plan; supersede it.
- Run `adr lint` before committing changes under `docs/adr/`. CI runs it on every PR, and the governing-decisions Action comments which ADRs govern the changed files. Read that comment and reconcile each governing decision (complies / departs / supersedes) in the PR description.
- Pin GitHub Actions to commit SHAs with a version comment. Never use a moving tag like `@v0`.
- The CLI is a dev dependency: `npx @adrkit/cli@0.20.1 <cmd>` if `adr` isn't on PATH.

## Non-negotiables

- Safety invariants in ADR-0004 are hard requirements. Any code path that could apply, delete, or overwrite state needs a test proving the invariant holds.
- Never log or persist secrets. Redact by default. Never commit real `.tfstate`, `.tfplan`, or evidence files (see `.gitignore`, `SECURITY.md`).
- Target is plain Azure primitives only (ADR-0005). Don't add vendor targets or a hosted service.
- Commands marked **VERIFY** in the playbook must be validated in a sandbox before the marker is removed.

## Conventions

- Go, cobra, `internal/` packages per spec §6. Table-driven tests; golden files for HCL rewrites.
- Commits are authored as the repo owner (mbeacom); do not set Claude as author or add co-author trailers.
- PR descriptions must not include a "Generated with Claude Code" line.
- Prefer official HashiCorp/Azure Go libraries over hand-rolled clients.

## Out of scope (v1)

Moving to another vendor, Sentinel translation, HCP Stacks/run tasks/no-code modules.
