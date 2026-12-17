---
schemaVersion: 0.2.0
id: "0005"
title: "Target plain Azure primitives, not another hosted control plane"
status: accepted
date: 2026-12-13
deciders: ["@mbeacom"]
tags: [product, scope]
scope: component
reversibility: one-way-door
blastRadius: component
relatesTo: ["0004"]
affects:
  - {type: path, pattern: "internal/target/**"}
  - {type: path, pattern: "internal/pipeline/**"}
  - {type: path, pattern: "docs/spec.md"}
provenance:
  authoredBy: agent-drafted
  ratifiedBy: "@mbeacom"
review:
  decidedAt: 2026-12-13T16:26:42Z
---

# ADR-0005: Target plain Azure primitives, not another hosted control plane

## Context

The December 2026 HCP Terraform suspension showed the risk of keeping state and runs in a single hosted control plane. Scalr, Spacelift, and env0 already ship migration tools that move customers onto *their* platforms. That trades one concentration risk for another, and it requires a reachable source API.

## Decision

We will migrate only to customer-owned Azure primitives: an `azurerm` backend on a hardened storage account, Entra workload identity federation, Key Vault, and pipelines in GitHub Actions or Azure DevOps. No groundstate-hosted service is involved, and groundstate stays out of the run path after migration.

## Options considered

### Option A: Plain Azure primitives (chosen)
Directly reduces third-party concentration risk. It's what an exit plan under DORA or TPRM guidance needs to show, and it doesn't compete with vendor tools.

### Option B: Pluggable targets (Azure plus other vendors)
**Pros:** a larger addressable market.
**Cons:** duplicates vendor-maintained tooling, and the test matrix multiplies.

### Option C: A groundstate-hosted control plane
**Cons:** recreates the exact risk the product exists to remove.

## Trade-offs

- Teams lose hosted-platform features (policy UI, run history, drift dashboards) unless they rebuild them in their pipelines.
- An Azure-only target narrows the audience to Azure estates.

## Consequences

- Easier: a clear positioning story; no service to run; uses only services an Azure customer already operates and governs.
- Harder: groundstate must ship good pipeline templates, because that's the replacement run path.
- **How we would know this was wrong:** if design partners consistently ask for a vendor target, or abandon migrations for lack of hosted features.
- Revisit if: OpenTofu or multi-cloud workspaces become the majority of partner demand.
