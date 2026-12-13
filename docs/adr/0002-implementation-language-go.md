---
schemaVersion: 0.2.0
id: "0002"
title: "Implement the CLI in Go"
status: proposed
date: 2026-12-13
deciders: ["@mbeacom"]
tags: []
scope: component
reversibility: one-way-door
blastRadius: component
relatesTo: []
affects:
  - {type: path, pattern: "cmd/**"}
  - {type: path, pattern: "internal/**"}
  - {type: path, pattern: "go.mod"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0002: Implement the CLI in Go

## Context

Most of the tool's work is glue across the Terraform and Azure ecosystems:

- reading the HCP Terraform API
- editing HCL without losing comments
- running `terraform`
- mapping Azure resources to Terraform types

Its value lies in correctness and in the reconstruct matcher, not in runtime performance. The workload is I/O-bound; most of the time goes to waiting on `terraform` and ARM.

The M1 spike (spec §8) is the first code. Every package under `internal/` and every dependency in spec §6 assumes a language, so we have to choose before writing code. Changing language after M1 means rewriting the HCL rewrite golden files, the manifest types and the state handling, which is why this is a one-way door.

The risky parts are parsing and API correctness: comment-preserving HCL edits, the HCP Terraform JSON:API, and the Terraform plan and state formats. Each has an official library in some languages and nothing usable in others.

## Decision

Use Go.

## Options considered

### Option A: Go (chosen)

| Need | Assessment |
|---|---|
| HCP Terraform API client | `go-tfe` (official) |
| Comment-preserving HCL edits | `hclwrite` (official, used by Terraform itself) |
| Run Terraform | `terraform-exec` (official) |
| Config inspection | `terraform-config-inspect` (official) |
| aztfexport resource mapping | can be imported as a library (aztfexport is Go) or run as a subprocess |
| Azure SDK | GA, mature |
| Contributor pool (Terraform/Azure tooling) | largest |
| Single static binary | yes |

### Option B: Rust

**Pros:** memory safety without GC, strong typing for the state and plan models, a single static binary, good performance if the matcher ever becomes CPU-bound.
**Cons:**
- No official HCP Terraform client, so we'd hand-roll the JSON:API client.
- HCL editing relies on community `hcl-edit`, which is less battle-tested than `hclwrite` for comment preservation.
- `hcl-rs` offers only partial config inspection.
- aztfexport is subprocess-only.
- The Azure SDK is still maturing, with narrower service coverage.
- The contributor pool for Terraform and Azure tooling is small.

### Option C: TypeScript (Node)

**Pros:** GA Azure SDK, a large general contributor pool, and the same runtime as our dev tooling (adrkit).
**Cons:**
- No official HCP Terraform client.
- Weak comment-preserving HCL editing and config inspection.
- aztfexport is subprocess-only.
- Shipping one binary needs bundling (pkg, bun compile), which complicates signing and the SBOM.

### Option D: Python

**Pros:** fast to prototype; Azure SDK is GA.
**Cons:** We found no maintained library that edits HCL while preserving comments (`python-hcl2` is a parser; its round-trip support was not evaluated). No official HCP Terraform client. Shipping a single binary is awkward (PyInstaller).

### Option E: Do nothing (playbook plus shell scripts only)

**Pros:** no code to maintain. The playbook already exists.
**Cons:** No place to enforce the safety invariants (ADR-0004) in tested code. HCL rewrites and matching become manual or `sed`-based. Thousands of workspaces don't scale by hand. This is the status quo the product exists to replace.

## Trade-offs

- Go's type system is weaker than Rust's for modelling state and plan invariants. We rely on tests (ADR-0004) rather than types to enforce them.
- Go binaries are larger than equivalent Rust binaries, more so if aztfexport is linked in as a library (open question, spec §9).
- We depend on HashiCorp's Go libraries keeping their APIs and licenses (MPL-2.0 for `hclwrite`, `go-tfe` and `terraform-exec`). An upstream licence or API change hits us directly.

## Consequences

- Easier: reusing the HashiCorp and Azure Go libraries removes most of the risky parsing and API work.
- Easier: Rust's main advantages (memory safety without GC, performance) don't move any business outcome for this tool.
- Harder: if a performance-critical component emerges later (for example, a large-estate matcher), it has to be isolated behind an interface. Rewriting it in another language would be a separate future decision.
- **How we would know this was wrong:**
  - During M1 we hand-roll a parser or API client because an official Go library couldn't do the job, for example `hclwrite` losing comments in a golden-file case we need.
  - Or, at M3, the matcher runs more than 10 minutes on the sample estate with CPU saturated (not waiting on I/O), and goroutine concurrency doesn't fix it.
- Revisit if: HashiCorp relicenses or deprecates `hclwrite`, `go-tfe` or `terraform-exec`, or OpenTofu support (spec §9) needs libraries that only exist outside Go.
