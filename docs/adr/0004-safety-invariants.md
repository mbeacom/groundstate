---
schemaVersion: 0.2.0
id: "0004"
title: "Migration safety invariants"
status: proposed
date: 2026-12-13
deciders: ["@mbeacom"]
tags: []
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: []
affects:
  - {type: path, pattern: "internal/state/**"}
  - {type: path, pattern: "internal/reconstruct/**"}
  - {type: path, pattern: "internal/verify/**"}
  - {type: path, pattern: "internal/rewrite/**"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0004: Migration safety invariants

## Context

A migration tool that destroys or replaces production resources is worse than no tool. Regulated buyers need hard guarantees, not best effort.

groundstate writes Terraform state and can run `terraform apply`. A wrong mapping in `reconstruct` turns an import into a replace. A stale backup pushed over newer state silently loses resources from management. Either one destroys production.

The buyer (spec §1) measures success as "zero unplanned destroys/replacements during migration", and a risk reviewer has to be able to rely on that without reading the code. These guarantees need to be fixed before M1, because `move` and `verify` are M1 commands.

## Decision

The CLI enforces, in code and in tests:
1. No deletes or mutations in the source system.
2. The only `apply` it may run is an import-only plan, behind an explicit flag.
3. Any `update`/`replace`/`delete` in a plan fails the workspace and attaches the diff.
4. Secrets are redacted from logs, the manifest, and evidence.
5. `move` refuses to overwrite a target state with a higher serial unless forced.

## Options considered

### Option A: Hard invariants enforced in code, each backed by a test (chosen)

| Dimension | Assessment |
|---|---|
| Guarantee strength | Holds regardless of operator skill or haste |
| Auditability | Each invariant maps to a named test a reviewer can cite |
| Operator friction | High: some workspaces stop and wait for a human |
| Cost | Every mutating code path needs a test proving the invariant |

### Option B: Best-effort warnings with a `--yes` / `--auto-approve` override

**Pros:** faster on clean estates, and familiar from `terraform apply -auto-approve`.
**Cons:** Under incident pressure the override becomes the default. A regulated buyer can't cite a guarantee that a flag removes.

### Option C: Policy-as-code over plan JSON (OPA/conftest or Sentinel-style rules the user configures)

**Pros:** flexible, and organizations can tighten or loosen the rules per workspace. It reuses tooling some teams already run.
**Cons:**
- The guarantee depends on each customer's policy set, so we can't make a product-level claim.
- It adds a dependency.
- A misconfigured policy fails open.

Plan-JSON checks remain the right *mechanism* for invariant 3. Option C is about who owns the rules.

### Option D: Defer to human plan review (the tool shows plans; people decide)

**Pros:** no gating logic to build.
**Cons:** Reviewing thousands of plans by eye doesn't scale, and a human misses one `replace` among a long list of imports. That's exactly the incident this decision exists to prevent.

### Option E: Do nothing (no tool-level guarantees)

**Cons:** It contradicts the buyer outcome in spec §1, and makes the tool more dangerous than the manual playbook.

## Trade-offs

- Some migrations stall at `failed` and wait for a human, even when the change would have been harmless (for example, a tag-only `update` caused by provider default drift). We accept that friction.
- `--force` on `move` (invariant 5) is an escape hatch, so the guarantee is conditional on not using it. Its use has to be loud and recorded in evidence.
- Each invariant needs its own test that fails when the invariant is broken. That's real ongoing cost on every PR touching `internal/state`, `internal/reconstruct`, `internal/verify` or `internal/rewrite`.

## Consequences

- Easier: a risk reviewer can cite five named guarantees and their tests.
- Harder: some migrations need human intervention. This is intended.
- Harder: each invariant needs a dedicated test that fails if it's violated (AGENTS.md non-negotiable).
- Relationship to the spec: spec §4 "Safety invariants" restates this list and adds the idempotency requirement from ADR-0003. Spec §4.1 (`verify` contract) and §4.2 (`move` rules) define how invariants 3 and 5 are evaluated. If the spec and this record disagree, this record governs until it's superseded.
- **How we would know this was wrong:**
  - Any unplanned destroy or replace during a design-partner migration.
  - Or an invariant test that can be deleted or weakened without CI failing.
  - Or, in the other direction, by M3 more than half of sample-estate workspaces stall at `failed` on changes reviewers judge harmless. That would mean the gate is too blunt and needs a reviewed allowlist mechanism.
- Revisit if: OpenTofu support (spec §9) brings state encryption, which affects invariants 4 and 5, or if partners need a controlled path to apply non-import changes during migration.
