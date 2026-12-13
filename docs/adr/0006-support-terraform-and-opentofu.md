---
schemaVersion: 0.2.0
id: "0006"
title: "Support both Terraform and OpenTofu as the execution engine"
status: proposed
date: 2026-12-13
deciders: ["@mbeacom"]
tags: [product, scope]
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: ["0004", "0005"]
affects:
  - {type: path, pattern: "internal/verify/**"}
  - {type: path, pattern: "internal/state/**"}
  - {type: path, pattern: "internal/rewrite/**"}
  - {type: path, pattern: "internal/engine/**"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0006: Support both Terraform and OpenTofu as the execution engine

## Context

Teams leaving HCP Terraform are choosing where to land, and some of them will move to OpenTofu at the same time, to cut a second dependency on one vendor's licence and roadmap. Supporting OpenTofu fits the concentration-risk argument behind ADR-0005.

Every command that runs a binary depends on this choice: `move` (`state push`), `verify` (`init`, `plan`, `show -json`), and `reconstruct`. So does every backend block `rewrite` generates. M1 builds `move` and `verify`, so the engine model has to be settled first.

Known differences that matter here:

- **Backend arguments:** the Azure DevOps OIDC argument is `ado_pipeline_service_connection_id` in Terraform but `ado_service_connection_id` in OpenTofu. Both read the env var `ARM_ADO_PIPELINE_SERVICE_CONNECTION_ID`. Terraform 1.13.3 rejected `oidc_azure_service_connection_id` in the sandbox.
- **State encryption:** OpenTofu supports client-side state encryption (`encryption` block or `TF_ENCRYPTION`, with keys from providers including Azure Key Vault). "OpenTofu cannot read your state file without the correct key."
- Both use plan JSON (`show -json`) and state format version 4. Byte-for-byte compatibility across versions is not guaranteed.

Sources: [OpenTofu state encryption](https://opentofu.org/docs/language/state/encryption/) and the [OpenTofu azurerm backend](https://opentofu.org/docs/language/settings/backends/azurerm/), both read 2026-12-13.

## Decision

We will support **Terraform and OpenTofu** as first-class engines in v1:

- Each workspace declares an `engine` (`terraform` | `tofu`) and a pinned version, defaulting from `migration.engine`. groundstate runs exactly that binary, at that version, through one engine interface (`internal/engine`) built on `terraform-exec` with a configurable binary path.
- Generated backend blocks use only arguments both engines accept. Engine-specific settings (ADO service connection, OIDC) go in `ARM_*` env vars, never in committed HCL.
- groundstate never stores or reads state-encryption key material. When OpenTofu encryption is configured, the operator supplies `TF_ENCRYPTION` (or the workspace's `encryption` block) in the environment. groundstate passes the environment through and redacts it (ADR-0004, invariant 4).
- Switching engines (Terraform → OpenTofu) is **not** done implicitly inside `move`. It's a separate, explicit step after a workspace reaches `verified`.

## Options considered

### Option A: Both engines behind one interface (chosen)

| Dimension | Assessment |
|---|---|
| Market fit | Covers teams staying on Terraform and teams exiting to OpenTofu |
| Safety | The same invariants (ADR-0004) apply to both, tested against both binaries |
| Cost | The CI matrix doubles for engine-touching packages, and compatibility differences must be tracked |

### Option B: Terraform only, with OpenTofu deferred to a later version

**Pros:** half the test matrix, and one set of argument names.
**Cons:** It excludes exactly the buyers most motivated by concentration risk. Retrofitting an engine abstraction after `move`/`verify` ship is harder than building it now.

### Option C: OpenTofu only

**Pros:** an open-source engine, no BSL licence questions.
**Cons:** Forces every customer to migrate engines during an incident, which adds a second risky change to the first one.

### Option D: Do nothing (assume whatever `terraform` is on PATH)

**Cons:** Non-reproducible. Evidence can't name the engine version, and a silent engine or version mismatch can corrupt state. That breaks ADR-0004.

## Trade-offs

- Two engines that drift apart over time. Each release of either can change plan JSON details, backend arguments, or import behaviour, so we have to track both changelogs.
- State encryption means some OpenTofu workspaces can't be read at all without operator-supplied keys. `move`/`verify` must fail clearly (`blocked`, with reason "state encrypted; supply TF_ENCRYPTION") and not guess.
- Engine-portable backend blocks give up a little convenience (ADO and OIDC settings live in env vars, not in HCL).

## Consequences

- Easier: one product covers both landing choices, and the exit-risk story extends to the engine itself.
- Harder: integration tests run on both engines. Sandbox results (playbook) must name the engine and version.
- Harder: the manifest gains `engine` and `engineVersion` (spec §3).
- **How we would know this was wrong:**
  - By M3, a meaningful share of engine-specific bugs (more than about 1 in 4 defects) come from engine divergence.
  - Or no design partner uses OpenTofu, which would mean the matrix cost buys nothing.
- Revisit if: OpenTofu and Terraform plan JSON or state formats diverge incompatibly, or `terraform-exec` stops working with the `tofu` binary.

## Action items

1. [x] M1: run the playbook's local experiments (import-only exit code, `state push` refusals, backend-only push) against `tofu` too. Done 2026-12-13 with OpenTofu 1.13.11, locally and on an azurerm sandbox (since deleted). Behaviour matches Terraform 1.13.3, except that OpenTofu bumps the serial on push on the local backend too.
2. [x] M1: confirm `terraform-exec` drives `tofu` for `init`/`plan`/`show`/`state push`. CI's `engine` matrix runs these on both engines; `move` and `verify run` were also run end to end against azurerm with `tofu`.
3. [ ] Still open: OpenTofu state encryption (`TF_ENCRYPTION`) handling, and the ADO service-connection argument, are only doc-checked.
