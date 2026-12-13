---
schemaVersion: 0.2.0
id: "0001"
title: "Record architecture decisions in git and enforce them with adrkit"
status: accepted
date: 2026-12-13
deciders: ["@mbeacom"]
tags: [process, adrkit]
scope: component
reversibility: two-way-door
blastRadius: component
relatesTo: []
affects:
  - {type: path, pattern: "docs/adr/**"}
  - {type: path, pattern: "AGENTS.md"}
  - {type: path, pattern: ".github/workflows/adr*.yml"}
provenance:
  authoredBy: agent-drafted
  ratifiedBy: "@mbeacom"
review:
  decidedAt: 2026-12-13T16:26:42Z
---

# ADR-0001: Record architecture decisions in git and enforce them with adrkit

## Context

groundstate is docs-first and will be iterated by humans and coding agents across many sessions. Agents start cold each session. A decision that isn't findable from the code it governs gets re-made, often differently. That's dangerous for a tool whose value rests on safety guarantees (ADR-0004).

## Decision

We will keep architecture decisions as markdown ADRs in `docs/adr/`, versioned in git alongside the code. We will manage them with **adrkit** (`@adrkit/cli`, pinned in CI):

- Every record carries `affects` matchers binding it to the paths it governs. A record with no matcher governs nothing.
- Agent-drafted records are `proposed` with `provenance.authoredBy: agent-drafted`. Only a human ratifies (`adr accept`).
- Replacements use `supersedes` on the new record. Accepted records are never edited to fit a new plan.
- CI (`.github/workflows/adr.yml`): `adr lint` over the whole corpus on every PR and push to `main`, plus the governing-decisions Action, which keeps one PR comment naming the decisions that govern the changed files.
- A weekly ARB queue issue (`.github/workflows/adr-queue.yml`) lists every `proposed` record and its review state.
- Actions are pinned to commit SHAs, never moving tags such as `@v0`.

## Options considered

### Option A: adrkit (chosen)
Typed frontmatter, path-bound governance (`explain`/`check`), lint in CI, ratification workflow, and agent skills that load decisions before planning.

### Option B: Plain MADR files, no tooling
**Pros:** zero dependencies; widely recognized format.
**Cons:** nothing binds a record to code, so agents must read every ADR or guess. No CI enforcement, and no proposed vs. accepted distinction that tooling respects.

### Option C: Do nothing (decisions in PR descriptions and chat)
**Cons:** decisions are lost between sessions. This is the failure mode we're designing against.

## Trade-offs

- Adds a Node-based dev tool to a Go repository. It's acceptable because it's dev/CI-only and never ships in the binary.
- Ties the repo to adrkit's schema versions. Lint failures on upgrade are possible.

## Consequences

- Easier: an agent can ask "what governs `internal/state/`?" and get a precise answer.
- Harder: every significant decision carries a small authoring cost.
- **How we would know this was wrong:** if ADRs are consistently skipped or rubber-stamped by M3, or if `adr check` never changes a plan, the overhead isn't paying for itself.
- Revisit if: the project gains contributors who can't run Node, or adrkit's schema churns enough to block CI.
