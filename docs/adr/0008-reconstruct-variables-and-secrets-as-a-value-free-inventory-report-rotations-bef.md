---
schemaVersion: 0.2.0
id: "0008"
title: "Reconstruct variables and secrets as a value-free inventory; report rotations before automating them"
status: proposed
date: 2026-12-13
deciders: ["@mbeacom"]
tags: [security, secrets, variables, incident]
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: ["0003", "0004", "0005", "0006"]
affects:
  - {type: path, pattern: "internal/secrets/**"}
  - {type: path, pattern: "internal/cli/secrets*.go"}
  - {type: path, pattern: "docs/spec.md"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0008: Reconstruct variables and secrets as a value-free inventory; report rotations before automating them

## Context

HCP Terraform is unavailable because of a security incident. Every workspace's variables and variable sets lived there:
- non-sensitive inputs such as region and SKU
- sensitive inputs such as API tokens and database passwords
- environment variables such as `ARM_CLIENT_SECRET`

Even when HCP is up, sensitive variables are **write-only**: no API returns their values. Since the outage is a security incident, every value HCP held must be **presumed exposed**. So the problem isn't "recover the secrets". It's to rebuild **which inputs each workspace needs** and **which credentials must be rotated**, then wire new values from Key Vault (ADR-0005) into the pipeline.

What is available offline, checked on 2026-12-13 with Terraform 1.13.3 unless noted:

| Source | What it gives | Holds values? |
|---|---|---|
| Config `variable` blocks | name, type, `sensitive`, whether a default exists | defaults only |
| `*.tfvars` / `*.auto.tfvars` in the repo | names and non-secret values someone committed | yes: committed values |
| State `sensitive_attributes` | paths of attributes derived from sensitive values. Verified: `terraform_data.input` fed by a sensitive variable is listed. The field exists from Terraform 0.15; older writers have none. | the state itself does, in plaintext |
| State resource types | resources that hold generated secrets: `random_password`, `tls_private_key`, `azuread_application_password`, storage account keys, and others | yes, in plaintext |
| Saved plan files (`.tfplan`) | **every input variable value, sensitive ones included, in plaintext** (verified) | yes |
| Entra ID | federated credentials whose issuer is `https://app.terraform.io` (or a TFE host); app client-secret metadata (key ID, expiry) | no |

The federated-credential trust is the most urgent item. It lets anyone who can mint HCP workload tokens act as the app, and it can be found without HCP.

ADR-0004 invariant 4 says never log or persist secret values. Invariant 2 says never change live infrastructure outside an import-only apply. Rotation changes live credentials, so it conflicts with invariant 2 as written.

## Decision

We will build `secrets` as **report-first**:

1. **Inventory, values never read or emitted.** For each workspace, groundstate lists the required inputs:
   - variables without defaults, with type and sensitivity; a variable whose sensitivity is unknown counts as sensitive
   - variables that `*.tfvars` set (names only)
   - provider credential environment variables the config implies (for example `ARM_*`)

   It also lists the secret-bearing state addresses: `sensitive_attributes` paths and the known generated-secret types. Each item gets a proposed Key Vault secret name and pipeline wiring (`TF_VAR_<name>` from Key Vault). Inventory output is names, types and paths only. Tests feed a marker value through every source and assert it reaches no output, evidence or manifest.
2. **Rotation report.** Each item gets a rotation class:
   - `rotate-at-source`: issued by a third party; rotate there
   - `rotate-in-terraform`: `-replace` a generated secret after `verify`
   - `rotate-in-entra`: client secrets; delete `app.terraform.io` federated credentials
   - `unknown`

   The report gives the exact command or step for each and records completion as evidence when the operator marks it done. Entra lookups are read-only.
3. **No act-mode yet.** groundstate does not rotate, delete credentials, or write to Key Vault until a later decision ratifies an act-mode and amends invariant 2 to allow it. That decision also settles whether rotation happens before or after `verify`.
4. **Plan files and state are not mined for values.** Where a plan file or state is found among backups, groundstate reports it as a **secret-bearing artifact to protect and rotate**. It does not extract values from it.

## Options considered

### Option A: value-free inventory and rotation report, act-mode later (chosen)

| Dimension | Assessment |
|---|---|
| Incident fit | High. Treats all HCP-held values as compromised, which is correct for a breach. |
| Invariant 4 | Holds. No values pass through groundstate. |
| Invariant 2 | Holds. Entra calls are reads only. |
| Effort | Moderate. Config parsing is shared with `reconstruct` step 1. |
| Operator work | Rotation is still manual, guided step by step. |

### Option B: recover values from plan files and state

**Pros:**
- Non-sensitive inputs such as region and SKU could be restored automatically, saving operator time.
- Plan files really do contain them.

**Cons:**
- It means reading the same files that hold every sensitive value.
- Any recovered secret is exactly what the incident may have exposed, so restoring it defeats rotation.
- It moves groundstate from "never touches values" to "parses secrets", which is a much larger blast radius for one bug.
- It could be narrowed to non-sensitive variables. But sensitivity in a plan comes from config that may have changed since, so the filter can't be trusted.

### Option C: automate rotation now

**Pros:**
- Fastest path to a rotated estate.
- `az ad app credential reset`, storage key regeneration and `-replace` are scriptable.

**Cons:**
- It mutates live credentials, against invariant 2, with no ratified safety model.
- A rotation that runs before consumers are rewired causes an outage.
- New secret values must flow into Key Vault without ever being printed. That path needs its own tests and review.
- It's irreversible: an old secret can't be un-rotated.

### Option D: do nothing (playbook checklist only)

**Pros:**
- No code, no risk.
- Playbook §1 already says "rotate every secret".

**Cons:**
- The operator has no per-workspace list of what each config needs, so the first pipeline run after the move fails on missing inputs, one at a time.
- Generated secrets in state and `app.terraform.io` trusts are easy to miss by hand, and nothing records that rotation happened.

## Trade-offs

- Operators still do every rotation by hand and type every non-sensitive value back in, even ones a plan file could have supplied. That is slower during an incident.
- The inventory is only as complete as its sources:
  - Variables set only in HCP with no matching `variable` block don't appear (Terraform would ignore them anyway).
  - States written by Terraform older than 0.15 have no `sensitive_attributes`, so their inventory is marked **incomplete**, not silently short.
- The list of secret-bearing resource types is curated and will lag new providers.

## Consequences

- **Easier:** `verify` failures from missing inputs are predictable. Reviewers get one evidence trail of what was rotated. Config parsing is built once and shared with `reconstruct`.
- **Harder:** a future act-mode needs its own ADR and an invariant-2 amendment.
- **How we would know this was wrong:**
  - Operators on a real migration recover non-sensitive inputs from plan files by hand anyway.
  - More than one workspace in a design-partner estate needs an input the inventory missed.
  - Manual rotation steps are skipped or done wrong in a way an act-mode would have prevented.
  - Review after the first design-partner migration.
- **Revisit if:** HCP returns and its API can supply non-sensitive variable values directly (HCP-mode discover). Or invariant 2 is amended to allow credential changes.

## Action items

1. [ ] Spec: add `secrets` to §4 (inventory and rotation report; no act-mode).
2. [ ] Build the value-free inventory with marker-value tests (invariant 4).
3. [ ] Read-only Entra check for federated credentials trusting `app.terraform.io` and TFE hosts.
4. [ ] Decide, in a later ADR, whether an act-mode exists, and the rotate-before-or-after-`verify` order.
