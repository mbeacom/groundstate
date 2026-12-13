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
The tool's work is mostly glue across the Terraform and Azure ecosystems: reading the HCP Terraform API, editing HCL without losing comments, running `terraform`, and mapping Azure resources to Terraform types. The value is in correctness and in the reconstruct matcher, not in runtime performance. The workload is I/O-bound and spends most of its time waiting on `terraform` and ARM.

Options considered: Go, Rust, TypeScript.

| Need | Go | Rust | TypeScript |
|---|---|---|---|
| HCP Terraform API client | `go-tfe` (official) | none official; hand-roll the JSON:API client | none official |
| Comment-preserving HCL edits | `hclwrite` (official, used by Terraform) | `hcl-edit` (community; less battle-tested) | weak |
| Run Terraform | `terraform-exec` (official) | subprocess (easy) | subprocess (easy) |
| Config inspection | `terraform-config-inspect` (official) | partial via `hcl-rs` | weak |
| aztfexport resource mapping | import as a library | subprocess only | subprocess only |
| Azure SDK | GA, mature | maturing; narrower service coverage | GA |
| Contributor pool (Terraform/Azure tooling) | largest | small | moderate |
| Single static binary | yes | yes | needs bundling |

## Decision
Use Go.

## Consequences
- Reuse of HashiCorp and Azure Go libraries removes most of the risky parsing and API work.
- Rust's main advantages (memory safety without GC, performance) don't move any business outcome for this tool.
- If a performance-critical component emerges later (e.g., a large-estate matcher), it can be isolated behind an interface. Rewriting it in another language is a future, separate decision.
