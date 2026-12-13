---
schemaVersion: 0.2.0
id: "0007"
title: "Map Azure resource IDs to Terraform types with the aztft library, not aztfexport"
status: proposed
date: 2026-12-13
deciders: ["@mbeacom"]
tags: [dependencies, reconstruct]
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: ["0002", "0004"]
affects:
  - {type: path, pattern: "internal/reconstruct/**"}
  - {type: path, pattern: "go.mod"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0007: Map Azure resource IDs to Terraform types with the aztft library, not aztfexport

## Context

`reconstruct` (spec §5) needs one thing from the Azure export tooling: given a live Azure resource ID, which `azurerm` Terraform resource types can it map to? Everything else aztfexport does — generating HCL, importing into state, running Terraform — groundstate either does itself or must *not* do (ADR-0004: never write resource config; only an import-only apply).

The spec left "aztfexport as a library vs a subprocess" open (§9). Running aztfexport v0.21.0 in a sandbox on 2026-12-13 showed several problems with calling it as a subprocess:

- **It writes state as a side effect.** `--generate-import-block` without `--hcl-only` imports into a local `terraform.tfstate`.
- **It fails on our own hardened backend.** With `allowSharedKeyAccess = false`, importing storage `queue_properties` and `table_properties` returns 403, and aztfexport exits 1 unless `--continue` is passed.
- **The CLI is fragile.** Flags are positional-sensitive, and the old playbook form failed with `More than one resource groups specified`. Output also depends on an empty working directory.
- **The mapping isn't 1:1.** One Azure ID yields several Terraform types; a storage account maps to three.

aztfexport does the ID→type mapping with `github.com/magodo/aztft` (MPL-2.0, v0.3.0, active as of 2026-12). aztft is a small library and CLI that answers exactly that question, including pseudo-IDs for data-plane and property-like resources.

## Decision

`internal/reconstruct` will call **`magodo/aztft` as a Go library**, behind a `TypeMapper` interface, to map Azure IDs (enumerated by groundstate via Azure Resource Graph) to candidate `azurerm` types.

- groundstate will **not** link or shell out to aztfexport at runtime. aztfexport stays a documented *manual* tool in the playbook.
- The aztft version is pinned in `go.mod` and upgraded deliberately. Its output is covered by matcher fixtures.

## Options considered

### Option A: aztft library behind an interface (chosen)

| Dimension | Assessment |
|---|---|
| Fit | Provides exactly the ID→type mapping the matcher needs, nothing more |
| Safety | Can't write state or config, so there is nothing to guard against (ADR-0004) |
| Binary size | Small compared to linking aztfexport |
| Risk | Single maintainer (bus factor 1); API not formally stable |

### Option B: aztfexport as a subprocess (`-n -g` mapping-only)

**Pros:** reuses aztfexport's own resource enumeration. It's a well-known tool, and Microsoft-documented.
**Cons:** It needs a separate binary on every runner, plus parsing its files and exit codes, and it's flag-fragile across releases. The mapping-only mode still writes provider scaffolding and runs `terraform init`. All the sandbox findings above apply.

### Option C: aztfexport as a library (`pkg/`)

**Pros:** in-process, typed.
**Cons:** It pulls in aztfexport's whole dependency tree (Terraform plugin clients, UI), which inflates the binary. Its packages are built for its own CLI, not as a stable API. It also still carries import and HCL code paths we must never call.

### Option D: Hand-maintained ID→type table in groundstate

**Pros:** no dependency, and full control.
**Cons:** The `azurerm` provider has 1,000+ resource types, plus data-plane pseudo-IDs. Keeping a table current would duplicate what aztft already maintains, and stale entries would cause silent mismatches.

### Option E: Do nothing (operators map manually using the playbook)

**Cons:** It defeats `reconstruct`, the matcher that spec §5 calls "the core IP".

## Trade-offs

- We depend on one maintainer's personal repository. aztfexport (in the `Azure` org) depends on it too, which lowers the risk, but if it goes stale we inherit the maintenance.
- aztft returns *candidates*. Ambiguity (several types for one ID) stays the matcher's problem, and the matcher must never guess (spec §5).
- Operators who already use aztfexport manually may see small differences between its mapping and ours if versions differ.

## Consequences

- Easier: `reconstruct` has no subprocess, no scratch directories, and no side-effect state. That simplifies ADR-0004 tests.
- Harder: groundstate owns Resource Graph enumeration itself.
- Harder: we have to watch aztft releases and re-run matcher fixtures on upgrade.
- **How we would know this was wrong:**
  - At M3, the aztft mapping is the cause of more than 5% of unmatched-live resources on the sample estate.
  - Or aztft has no release for more than 6 months while new `azurerm` major versions ship.
- Revisit if: aztft is archived, relicensed, or moved under the `Azure` org with a stable API (which would be good news), or Microsoft ships an official ID→type API.

## Action items

1. [ ] M3: wrap aztft in `internal/reconstruct/typemap` with fixture tests, including multi-type IDs such as storage accounts.
2. [ ] Check aztft's own dependencies for anything that needs Azure credentials at mapping time.
