---
schemaVersion: 0.2.0
id: "0003"
title: "Manifest-driven, idempotent workflow"
status: proposed
date: 2026-12-13
deciders: ["@mbeacom"]
tags: []
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: []
affects:
  - {type: path, pattern: "internal/manifest/**"}
  - {type: path, pattern: "cmd/**"}
provenance:
  authoredBy: agent-drafted
---

# ADR-0003: Manifest-driven, idempotent workflow

## Context

Migrations span hundreds of workspaces, multiple days, and multiple people. Runs will be interrupted. Reviewers (including risk functions) need to see intent before anything changes.

The commands in spec §4 run in sequence (`discover` → `plan` → `target` → `move`/`reconstruct` → `rewrite` → `verify` → `report`), often by different people and on different days. Something has to carry each workspace's chosen strategy, its target location, and how far it has progressed from one command to the next.

Where that state lives decides three things:

- whether a run can resume after interruption
- whether a reviewer can approve intent *before* a mutating step
- whether the exit evidence (spec §1) can show who decided what, and when

## Decision

All commands read from and write to one versioned manifest (`groundstate.yaml`) that is committed to git. Each workspace carries a `status.phase`. Mutating commands are idempotent and record their result before proceeding.

## Options considered

### Option A: One git-committed manifest with per-workspace status (chosen)

| Dimension | Assessment |
|---|---|
| Resumability | Re-running a command skips phases already recorded |
| Reviewability | Intent is a normal PR diff; risk reviewers need no new tool |
| Audit trail | Git history plus evidence paths in `status` |
| Concurrency | Weak: concurrent writers conflict on the same file (see Trade-offs) |
| Infrastructure | None beyond git |

### Option B: Imperative CLI, flags only, no persisted plan

**Pros:** simplest to build; familiar (`terraform`-style).
**Cons:** Nothing to review before a mutation, and no resume point. Every operator must reconstruct intent from shell history, and evidence has nothing to tie back to.

### Option C: Local or remote state store (SQLite file or a small service/table)

**Pros:** handles concurrent writers and per-workspace locking properly, and scales to thousands of workspaces without merge conflicts.
**Cons:** Reviewers can't diff intent in a PR. A SQLite file in git is opaque. A remote store adds infrastructure, and a hosted one moves toward the control plane ADR-0005 rules out.

### Option D: One manifest file per workspace, no aggregate

**Pros:** no merge conflicts between workspaces. Each file maps cleanly to one PR.
**Cons:** No single view for a risk reviewer, and no place for cross-workspace data (unsupported features, remote-state dependencies). Fleet-wide planning becomes a directory scan.

### Option E: Do nothing (operators follow the playbook and track progress in a spreadsheet or ticket)

**Cons:** The state isn't machine-readable, so commands can't be idempotent. That's the failure mode in the Context.

## Trade-offs

- A single file creates contention. Two operators running `move` on different workspaces at once will both write `status` and conflict on merge. We take that on deliberately, and the spec limits it (one writer per workspace, serialized CI runs).
- The schema becomes a public contract early, before we know it well. `apiVersion: groundstate.dev/v1alpha1` signals instability, but users will still depend on it.
- Writing results back into a committed file means mutating commands produce git changes, and someone has to commit them.

## Consequences

- Easier: runs are resumable and reviewable through the normal PR flow.
- Harder: the manifest schema becomes a public contract, so it's versioned (`apiVersion`) from day one.
- Harder: sensitive values never go in the manifest. They're referenced by Key Vault URI instead.
- **How we would know this was wrong:**
  - By M3, design partners routinely hit merge conflicts on `status` that block parallel operators.
  - Or partners split the manifest themselves.
  - Or risk reviewers approve migrations without opening the manifest diff.
- Revisit if: a single estate exceeds roughly 1,000 workspaces in one manifest, or partners need several operators working concurrently on the same manifest. Splitting status into per-workspace files (Option D for status only) is the likely successor.
