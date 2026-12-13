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

## Decision
The CLI enforces, in code and in tests:
1. No deletes or mutations in the source system.
2. The only `apply` it may run is an import-only plan, behind an explicit flag.
3. Any `update`/`replace`/`delete` in a plan fails the workspace and attaches the diff.
4. Secrets are redacted from logs, the manifest, and evidence.
5. `move` refuses to overwrite a target state with a higher serial unless forced.

## Consequences
- Some migrations need human intervention; this is intended.
- Each invariant needs a dedicated test that fails if it is violated.
