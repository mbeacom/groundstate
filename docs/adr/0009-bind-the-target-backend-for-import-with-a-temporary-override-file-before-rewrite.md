---
schemaVersion: 0.2.0
id: "0009"
title: "Bind the target backend for import with a temporary override file, before rewrite"
status: proposed
date: 2026-12-14
deciders: ["@mbeacom"]
tags: [reconstruct, safety, engine]
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: ["0003", "0004", "0006"]
affects:
  - {type: path, pattern: "internal/cli/reconstruct_apply.go"}
  - {type: path, pattern: "internal/verify/run.go"}
  - {type: path, pattern: "internal/engine/engine.go"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0009: Bind the target backend for import with a temporary override file, before rewrite

## Context

`reconstruct --apply-imports` (spec §5 step 6) must run `plan` and `apply` against the **target** azurerm backend. The workspace config must stay committed and unchanged while it does.

The reconstruct phase graph (spec §3.1, ADR-0003, proposed) is `targeted → reconstructed → rewritten → verified`. At `reconstructed` the committed backend is therefore still the HCP `cloud {}` block. Init on that config talks to HCP, which is down for the incident. Even if HCP were up, that state is the wrong one.

`move` doesn't have this problem: it pushes state from a scratch directory that holds only a backend block, so it never needs the config. Importing does need the config, and module sources are often relative paths (`../modules/net`), so copying the module elsewhere breaks them.

Two facts were measured on Terraform 1.13.3 and OpenTofu 1.13.11 (2026-12-14):
- An `*_override.tf` file containing `terraform { backend "…" {} }` replaces a `cloud {}` block at init on both engines.
- A saved plan whose state has since changed is rejected at apply ("Saved plan is stale"), on both engines.

## Decision

We will bind the target for the length of one `--apply-imports` run by writing `groundstate_backend_override.tf` into the module directory, then removing it.

- The file contains only the manifest's azurerm backend block and starts with a marker line.
- It is written only into a clean git tree.
- A stale copy carrying the marker is removed before the run. A file of that name without the marker is refused, never removed.
- If removal fails, the workspace is `failed`, never `reconstructed`.
- Init must then bind exactly the target (spec §4.1 backend check), or nothing is planned.
- Only the saved plan file that was classified `import-only` is applied (ADR-0004 invariant 2).

## Options considered

### Option A: temporary override file in place (chosen)

| Dimension | Assessment |
|---|---|
| Config fidelity | The real module, relative module paths included; nothing is copied |
| Committed tree | Unchanged after the run; `.terraform/` and a new `.terraform.lock.hcl` may appear and are reported |
| Failure mode | A killed run leaves the marked file. The next run removes it, and git shows it meanwhile |
| Engine support | Verified on both engines (ADR-0006) |

### Option B: run `rewrite` before `reconstructed`

Change the phase order to `targeted → rewritten → reconstructed → verified`, so the committed backend already points at the target.

- **Pros:** no temporary file; the engine runs exactly the committed config.
- **Cons:**
  - It changes the phase graph in ADR-0003 (proposed) and spec §3.1.
  - The repo's backend would point at an empty target before any import had been checked.
  - A CI pipeline that runs on merge would then plan a full create against the empty state.

This is the main alternative, and the one to choose if the owner prefers a committed-only config.

### Option C: copy the module to a scratch directory

- **Pros:** the checkout is never touched.
- **Cons:** relative module sources and `file()` paths break, and copying the whole repo is heavy and still fragile.

### Option D: `-backend-config` overrides at init

- **Cons:** this only works when the config already declares `backend "azurerm"`. It cannot replace a `cloud {}` block.

### Option E: do nothing (hand-run imports)

- **Cons:** the operator edits the backend by hand and runs `apply`. Nothing enforces the import-only gate or binds the backend.

## Trade-offs

- groundstate writes a file into the user's checkout, even briefly. That contradicts the otherwise reviewable-edits-only stance of `rewrite`.
- The engine runs config the repo doesn't contain: the committed config plus the override. Evidence records the bound backend, and init's backend check fails closed.
- A user override that sorts after ours and sets a backend would win. The backend check then fails, so this costs a run, not safety.

## Consequences

- **Easier:** imports land in the target before the repo switches backends. `rewrite` and `verify` then run against a state that already holds them.
- **Harder:** two code paths bind the target (scratch directory for `move`, override for import), and both need the backend check.
- **How we would know this was wrong:**
  - an override file found committed in any migrated repo, or
  - any run where init bound a backend other than the target and the backend check didn't stop it, or
  - operators reporting that the leftover-file handling confused them.
- **Revisit if:** the owner reorders phases (Option B), or either engine changes how override files merge the `terraform` block.

## Action items

1. [x] Implement and test: fake-engine gate tests, a real-binary test on both engines in CI, and a live sandbox run on both engines.
2. [ ] Owner: ratify, or choose Option B and reorder phases.
