# groundstate — product and technical spec

> Status: draft v0.1. The [playbook](playbook.md) is the source of truth for *what* has to happen. This spec describes how the CLI automates it.

## 1. Problem and outcome

**Problem.** Teams that keep both Terraform state and runs in a hosted control plane (HCP Terraform) lose the ability to change production when that service is unavailable. Existing migration tools need the source API to be reachable, and they move you to another vendor.

**Business outcomes (what a buyer pays for):**

| Outcome | Measure |
| --- | --- |
| Restore change capability fast | Time from "HCP down" to the first safe `apply` on Azure, per workspace |
| Reduce concentration risk | % of workspaces with state in customer-owned storage |
| Satisfy third-party exit requirements | A tested exit plan with evidence, per workspace (DORA, interagency TPRM) |
| Avoid incidents during the move | Zero unplanned destroys/replacements during migration |

**Primary user:** a platform engineer at a regulated enterprise (FSI first), running dozens to thousands of workspaces on Azure.

**Secondary user:** a risk/compliance reviewer who consumes the evidence pack.

## 2. Scope

### In scope (v1)

- Source: HCP Terraform and Terraform Enterprise (online), or **repos only** (offline).
- Target: `azurerm` backend, Entra workload identity federation, Key Vault, GitHub Actions or Azure DevOps pipelines.
- State: move (copy exists) or reconstruct (no copy).
- Config rewrite: `cloud {}` / `backend "remote"` → `backend "azurerm"`, with PRs opened.
- Verification: zero-diff plan gate plus an evidence pack.

### Out of scope (v1)

- Moving to another hosted vendor.
- Sentinel → OPA or Azure Policy translation (inventoried and reported only).
- HCP Stacks, run tasks, no-code modules, private registry migration (registry is reported; see Open questions).
- Non-Azure provider resources in `reconstruct` (reported as gaps).

## 3. Core concept: the manifest

Everything flows through one reviewable, git-committable file, `groundstate.yaml`. Commands read it, act on it, and record results back into it. This keeps runs idempotent and resumable, and it gives humans a single thing to review.

```yaml
apiVersion: groundstate.dev/v1alpha1
kind: Migration
metadata:
  name: fsi-platform
source:
  type: hcp            # hcp | tfe | offline
  organization: contoso
  hostname: app.terraform.io
target:
  backend:
    subscriptionId: 00000000-0000-0000-0000-000000000000
    resourceGroup: rg-tfstate-prod
    storageAccount: sttfstateprod001
  pipeline: github-actions   # github-actions | azure-devops
  identity: federated
workspaces:
  - name: payments-core-prod
    repo: github.com/contoso/payments-core
    path: infra/prod
    strategy: move     # move | reconstruct | defer
    stateSource: backup://backups/payments-core-prod.tfstate
    container: payments-core
    key: prod.terraform.tfstate
    scope:             # used by reconstruct only
      resourceGroups: [rg-payments-prod]
    status:
      phase: verified  # discovered | planned | targeted | moved | rewritten | verified | failed
      lastPlanExitCode: 0
      evidence: evidence/payments-core-prod/2026-12-14T15-02Z.json
unsupported:
  - workspace: payments-core-prod
    kind: sentinel-policy
    name: require-tags
    note: reported only; no automatic translation
```

The manifest schema is versioned. Generate a JSON Schema from Go types for editor validation.

## 4. Commands

All commands support `--manifest`, `--dry-run`, `--output json|table`, and `--workspace` (filter, repeatable).

| Command | Reads | Writes | Notes |
| --- | --- | --- | --- |
| `discover` | TFC API *or* repos | manifest (workspaces, vars metadata, varsets, VCS links, run triggers, policies) | Offline mode scans repos for `cloud`/`remote` blocks. Never reads sensitive values. |
| `plan` | manifest | manifest (strategy, container/key, scope defaults), human report | Picks `move` when a state source exists, otherwise `reconstruct`. |
| `target` | manifest | Azure resources; pipeline files; federated credentials | Emits Terraform/Bicep for the backend rather than calling ARM directly by default (`--apply` to provision). |
| `move` | state source | target blob | Validates lineage/serial/version; refuses to overwrite a newer serial without `--force`. |
| `reconstruct` | Azure (ARG/aztfexport) + repo config | `imports.tf` per workspace | Generates import blocks mapped to existing config addresses; never writes resource config. |
| `rewrite` | repo | branch + PR | HCL rewrite preserving comments/formatting. |
| `verify` | target | evidence pack | Runs `init -reconfigure` + `plan -detailed-exitcode`; exit 0 is required to reach `verified`. |
| `report` | manifest + evidence | Markdown/HTML exit-plan report | Built for a risk reviewer. |

### Safety invariants

1. Never delete or mutate anything in the source.
2. Never `apply` anything except an import-only plan, and only with `--apply-imports`.
3. A plan with any `update`, `replace`, or `delete` blocks the workspace at `failed` with the diff attached.
4. Secrets never hit logs, the manifest, or evidence. Redact by default.
5. Every mutating step is idempotent and records its result before moving on.

## 5. Reconstruct algorithm (v1)

1. Parse the workspace config (`terraform-config-inspect` or HCL directly) into the expected resource addresses and types, expanding `count`/`for_each` where the keys are statically known.
2. Enumerate live resources in scope with Azure Resource Graph, then use aztfexport's resource→type mapping.
3. Match expected addresses to live IDs:
   - exact name match on the `name` attribute when it's a literal
   - tag hints (`groundstate:address`, or common tag conventions)
   - type + resource group uniqueness (one candidate → match)
   - otherwise mark **ambiguous** for a human, and never guess
4. Emit `import {}` blocks for matches, plus a report of unmatched-expected and unmatched-live resources.
5. Run `plan`. Success is imports only, with zero changes.

The matcher is the core IP. It needs a strong fixture-based test corpus.

## 6. Architecture

- **Language:** Go (see [ADR-0002](adr/0002-implementation-language-go.md)).
- **Layout:**

  ```bash
  cmd/groundstate/        # cobra entrypoint
  internal/manifest/      # types, load/save, schema gen
  internal/source/hcp/    # go-tfe adapter
  internal/source/offline/
  internal/target/azure/  # backend, identity, Key Vault
  internal/pipeline/      # GH Actions / ADO templates (text/template, embedded)
  internal/state/         # pull/push, lineage checks
  internal/reconstruct/   # ARG + aztfexport + matcher
  internal/rewrite/       # hclwrite edits, PR creation
  internal/verify/        # terraform-exec, evidence
  testdata/
  ```

- **Key dependencies:** `hashicorp/go-tfe`, `hashicorp/hcl/v2` (`hclwrite`), `hashicorp/terraform-exec`, `hashicorp/terraform-config-inspect`, `Azure/aztfexport` (library or subprocess, TBD), Azure SDK for Go, `spf13/cobra`, `google/go-github`.
- **Distribution:** goreleaser → GitHub Releases, Homebrew tap, winget; signed checksums; SBOM.

## 7. Testing strategy

- Unit: manifest round-trip, HCL rewrite golden files, matcher fixtures.
- Integration: a throwaway HCP Terraform org and Azure subscription; tagged CI job, manual trigger.
- E2E acceptance: a sample estate (approximately 10 workspaces with modules, `for_each`, and a remote-state dependency) migrated end to end, which must reach `verified` for all.

## 8. Milestones

| Milestone | Contents | Exit criteria |
| --- | --- | --- |
| M0 | Playbook published; repo scaffold; ADRs 0001–0003 | Playbook validated in a sandbox |
| M1 (spike, ~2 weeks) | `discover` (offline + HCP), manifest, `rewrite`, `move`, `verify` | One sample workspace reaches `verified` |
| M2 | `target` (backend + federated identity + GH Actions) | Pipeline-run plan exit 0 |
| M3 | `reconstruct` v1 + matcher corpus | ≥80% auto-match on the sample estate, zero false matches |
| M4 | `report` evidence pack; ADO pipelines | Reviewed by one design partner's risk function |

**Go/no-go after M1:** 2–3 design partners committed.

## 9. Open questions

- Microsoft outside-activity / OSS policy: personal repo vs. Microsoft-sanctioned asset?
- aztfexport as a library vs. a subprocess (API stability, license, binary size).
- Private module registry: out of scope, or a simple "mirror to a Git tag / Azure Artifacts" helper?
- OpenTofu support (state encryption, `tofu` binary) — cheap to add early?
- Multi-cloud workspaces (AWS/GCP resources alongside Azure) — report only?
