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

## Decision
All commands read from and write to one versioned manifest (`groundstate.yaml`) that is committed to git. Each workspace carries a `status.phase`. Mutating commands are idempotent and record their result before proceeding.

## Consequences
- Resumable and reviewable via normal PR flow.
- The manifest schema becomes a public contract. Version it (`apiVersion`) from day one.
- Sensitive values never go in the manifest; reference them via Key Vault URIs instead.
