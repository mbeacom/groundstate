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

**Primary user:** a platform engineer at a regulated enterprise, running dozens to thousands of workspaces on Azure.

**Secondary user:** a risk/compliance reviewer who consumes the evidence pack.

## 2. Scope

### In scope (v1)

- Source: HCP Terraform and Terraform Enterprise (online), or **repos only** (offline).
- Target: `azurerm` backend, Entra workload identity federation, Key Vault, GitHub Actions or Azure DevOps pipelines.
- Engine: **Terraform and OpenTofu**, both first-class, pinned per workspace ([ADR-0006](adr/0006-support-terraform-and-opentofu.md)).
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
  name: contoso-platform
engine:                # default for every workspace (ADR-0006)
  name: terraform      # terraform | tofu
  version: 1.13.3      # exact pin; groundstate runs only this binary version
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
  identity:
    type: federated            # federated only in v1
    tenantId: 00000000-0000-0000-0000-000000000000
    clientId: 00000000-0000-0000-0000-000000000000   # app registration or UAMI; IDs only, never secrets
workspaces:
  - name: payments-core-prod
    repo: github.com/contoso/payments-core
    path: infra/prod
    strategy: move     # move | reconstruct | defer
    engine: {name: tofu, version: 1.13.11}   # optional per-workspace override
    stateSource: backup://backups/payments-core-prod.tfstate
    container: payments-core
    key: prod.terraform.tfstate
    scope:             # used by reconstruct only
      subscription: 00000000-0000-0000-0000-000000000000  # optional; or --subscription
      resourceGroups: [rg-payments-prod]
      exclude: [random_password.db]  # optional; never imported (see §5)
    status:
      phase: verified  # see §3.1 for the phase graph
      reason: ""       # required when phase is failed or blocked
      lastGoodPhase: ""  # required when phase is failed or blocked; a retry resumes here
      updatedAt: 2026-12-14T15:02:11Z
      plan:
        classification: clean       # clean | import-only | dirty (see §4.1)
        imports: 0
        blocking: 0                 # count of non-allowlisted resource_changes
      evidence: evidence/payments-core-prod/2026-12-14T15-02Z.json
unsupported:
  - workspace: payments-core-prod
    kind: sentinel-policy
    name: require-tags
    note: reported only; no automatic translation
```

The manifest schema is versioned. Generate a JSON Schema from Go types for editor validation.

### 3.1 Manifest rules (M1)

**Phases.** `status.phase` moves forward only along the graph for its strategy:

| Strategy | Phase sequence |
| --- | --- |
| `move` | `discovered` → `planned` → `targeted` → `moved` → `rewritten` → `verified` |
| `reconstruct` | `discovered` → `planned` → `targeted` → `reconstructed` → `rewritten` → `verified` |
| `defer` | `discovered` → `planned` (terminal until the strategy changes) |

- Any phase can go to `failed` (a gate tripped or a command errored) or `blocked` (needs a human, for example an ambiguous match or a `move` refusal). Both require a non-empty `status.reason`.
- Workspace names follow HCP's rules: letters, digits, `-` and `_`, at most 90 characters, starting with a letter or digit. Names become directory names under `evidence/` and `.groundstate/work/`.
- Re-running the command that failed retries from `status.lastGoodPhase`: it may re-enter that phase or the one after it, never skip ahead. Only a strategy change (`plan --strategy`, §4.7) moves a workspace backwards: it resets to `discovered` and plans again, so it ends `planned` or `blocked`.
- In M1, `target` runs in check-only mode: it confirms the container exists and that the credential groundstate runs with can list it, then records `targeted` (§4.7). The pipeline identity's access is not checked yet. Provisioning (`target --apply`) comes in M2.

**`stateSource` schemes.**

| Scheme | Meaning |
| --- | --- |
| `backup://<path>` | Path relative to the manifest file |
| `file://<absolute path>` | Absolute local path |
| `hcp://<org>/<workspace>` | Pull current state through the HCP/TFE API; needs `source.type` `hcp` or `tfe`. Not built yet: no command reads from HCP. |

- Empty or absent means no copy exists, so `discover` proposes `reconstruct`. `plan` checks the strategy; it never changes one without `--strategy`.
- Anything else is a validation error. State files themselves are never committed (see `.gitignore`).

**Source types.**

| `source.type` | Requires | Forbids |
| --- | --- | --- |
| `hcp` | `organization`; `hostname` defaults to `app.terraform.io` | — |
| `tfe` | `organization` and `hostname` | — |
| `offline` | nothing | `hcp://` state sources |

The manifest accepts `hcp` and `tfe` today, but no command reads from HCP yet. Only `offline` works end to end.

**Writers.** At most one process mutates a given workspace's entry at a time.
- In CI this is enforced with `concurrency: groundstate-<workspace>` (Actions) or an exclusive lock (ADO).
- Locally, commands take an advisory lock file next to the manifest.
- Commands rewrite only the `status` subtree of the workspaces they touch, so concurrent runs on *different* workspaces produce mergeable diffs.

**Engines.** Every command that runs a binary resolves `engine` (the workspace value, falling back to the top-level one) and refuses to run if the binary on hand doesn't report exactly that version.
- Generated backend blocks contain only arguments both engines accept (`storage_account_name`, `container_name`, `key`, `use_azuread_auth`, optionally `resource_group_name`).
- OIDC and Azure DevOps settings go in `ARM_*` env vars, because the argument names differ: Terraform's `ado_pipeline_service_connection_id` vs OpenTofu's `ado_service_connection_id`, while both read `ARM_ADO_PIPELINE_SERVICE_CONNECTION_ID`.
- OpenTofu state encryption is configured only through the operator's environment (`TF_ENCRYPTION`) or the workspace's own `encryption` block. The manifest never holds key material. Encrypted state that can't be read → `blocked` with reason `state encrypted; supply TF_ENCRYPTION`.
- Changing engines is never a side effect of `move`; it's an explicit step after `verified`.

**Validation.** Unknown fields are an error under `v1alpha1`. That's strict on purpose, so typos never pass silently.

## 4. Commands

All commands take `--manifest` and `--output json|table`.
- `--workspace` (repeatable) selects workspaces. It is required by `move`, `rewrite`, `reconstruct`, `verify run` and `secrets inventory`. It is optional for `plan` and `target`, where the default is every eligible workspace.
- `--dry-run` exists on `discover`, `plan`, `target`, `rewrite` and `reconstruct`. `move` and `verify run` have no dry run: their only writes are the step itself and its evidence.

To try the commands end to end, see [walkthrough.md](walkthrough.md).

| Command | Reads | Writes | Notes |
| --- | --- | --- | --- |
| `discover` | TFC API *or* repos + state backups | manifest workspaces. Offline: name, repo, path, strategy, stateSource, container, key, phase `discovered`. HCP mode, later: also vars metadata, varsets, VCS links, run triggers, policies | Offline mode (M1, §4.4) scans repos for `cloud`/`remote` blocks and matches state backups. HCP mode is later. Never reads sensitive values. |
| `plan` | manifest, state source (metadata only) | manifest (status; strategy and empty container/key with `--strategy`), evidence | Checks what the strategy needs and records `planned` or `blocked`, per §4.7. `discover` proposes the strategy: `move` when a state source exists, otherwise `reconstruct`. |
| `target` | manifest, Azure storage (data-plane list) | manifest (status), evidence; M2: Azure resources, pipeline files, federated credentials | M1 is check-only, per §4.7. M2 emits Terraform/Bicep for the backend rather than calling ARM directly by default (`--apply` to provision). |
| `move` | state source | target blob | Validates lineage/serial/version per §4.2; refuses to overwrite a newer serial. `--force` is not built in M1, so every forceable refusal ends `blocked`. |
| `reconstruct` | Azure (Resource Graph + aztft type mapping) + repo config | `groundstate_imports.tf` per workspace | Generates import blocks mapped to existing config addresses, per §5; never writes resource config. Imports only with `--apply-imports`, and only an import-only plan (§5 step 6). |
| `rewrite` | repo | working-tree edit (M1); branch + PR later | `rewrite --workspace <name> --checkout <clone>`: HCL rewrite preserving comments/formatting, per §4.3. |
| `verify` | target | evidence pack | `verify run --workspace <name> --checkout <clone>` runs `init -reconfigure`, `plan -out`, and `show -json` in `<clone>/<path>`; classifies per §4.1. Zero changes are required to reach `verified`. `verify classify <plan.json>` classifies offline and changes nothing. |
| `secrets inventory` | repo config, tfvars, state source | evidence only | Names-only inventory and rotation report, per §4.5 (ADR-0008, proposed). |
| `secrets entra` | Microsoft Graph, ARM (read-only) | evidence only | Federated credentials trusting HCP/TFE, and those apps' credentials, per §4.6. |
| `report` | manifest + evidence | Markdown/HTML exit-plan report | Built for a risk reviewer. Not built yet (M4). |

### Safety invariants

These restate [ADR-0004](adr/0004-safety-invariants.md), which governs if the two disagree.

1. Never delete or mutate anything in the source.
2. Never `apply` anything except an import-only plan (§4.1 classification `import-only`), and only with `--apply-imports`.
3. A plan with any `update`, `replace`, or `delete` blocks the workspace at `failed` with the diff attached. (§4.1 applies this as an allowlist, so `create` and `forget` block too; see the open question in §9.)
4. Secrets never hit logs, the manifest, or evidence. Redact by default.
5. `move` refuses to overwrite a target state with a higher serial unless forced (§4.2). Forcing is not built in M1, so the refusal always holds.
6. Every mutating step is idempotent and records its result before moving on ([ADR-0003](adr/0003-manifest-driven-workflow.md)).

### 4.1 `verify` contract

In §4.1 and §4.2, `terraform` means the workspace's resolved engine binary (`terraform` or `tofu`, §3.1). Both produce the same plan-JSON and state formats. The behaviours here were measured on Terraform 1.13.3 and re-checked on OpenTofu 1.13.11 (2026-12-13). The checks covered:
- an import-only plan exits `2` with `["no-op"]` plus `importing`
- on azurerm, the first `init` creates an empty state
- `move` into it, then an idempotent re-run
- `verify run` reaching `verified`
- drift failing
- a newer target blocking `move`
- the engine's own `state push` refusals

The one difference: OpenTofu bumps the serial on push on the local backend too.

**Classification.** Never use `terraform plan -detailed-exitcode` to decide success. An import-only plan exits `2`, exactly like a plan with real changes (observed on Terraform 1.13.3 locally; the exit code doesn't depend on the backend). Instead:

1. Run `terraform init -reconfigure -input=false`.
   - **Backend check:** read the backend binding init recorded (`<TF_DATA_DIR or .terraform>/terraform.tfstate`; no record means the implicit `local` backend). Unless it's `azurerm` with the manifest's storage account and the workspace's container and key, the workspace is `failed` and no plan runs. A clean plan against HCP (an unrewritten `cloud {}` block) or against local state proves nothing about the target.
   - Then run `terraform plan -input=false -lock-timeout=5m -out=<tmp>`, then `terraform show -json <tmp>`. `<tmp>` is a private temp directory that's removed afterwards.
2. Classify each entry of `resource_changes[]` by `change.actions`:

   | `change.actions` | Classification |
   | --- | --- |
   | `["no-op"]` without `change.importing` | unchanged |
   | `["no-op"]` with `change.importing` | import |
   | `["read"]` on a data source (`mode: data`) | allowed |
   | anything else, including `create`, `update`, `delete`, `["delete","create"]`, `["create","delete"]`, `forget`, and any future action | **blocking** |

   An import whose `actions` is `["update"]` is blocking. So is `["read"]` on a managed resource, an empty `actions` list, and a plan Terraform marks incomplete (`complete: false`, from `-target` or deferred changes) or that has `deferred_changes`.
3. The workspace classification:

   | Plan contents | Classification |
   | --- | --- |
   | No blocking entries and no imports | `clean` |
   | Imports, no blocking entries | `import-only` |
   | Any blocking entry | `dirty` |

4. Output changes (`output_changes`) are recorded in evidence but don't block.
5. `resource_drift` is recorded in evidence but doesn't block on its own. Drift that leads to a change shows up in `resource_changes`.

**Phase result.**

| Result | Phase | Notes |
| --- | --- | --- |
| `clean` | `verified` | |
| `import-only` | `failed` | reason `imports pending; run reconstruct --apply-imports` |
| `dirty` | `failed` | evidence lists each blocking address and its actions (no values) |
| wrong backend after init | `failed` | reason names the bound and expected backends |
| Terraform error (exit 1, init or lock failure) | `failed` | reason names the failed step only (`engine plan failed`); evidence records the step. Engine stderr is never persisted, because it can quote values. `--show-engine-output` streams it to the operator's terminal. |

**CLI exit codes**, aggregated over every workspace the command selected:

| Code | Meaning |
| --- | --- |
| `0` | Every selected workspace ended `verified` (or was already `verified` and unchanged) |
| `1` | groundstate itself failed: usage error, unreadable manifest, missing `terraform` binary |
| `2` | At least one workspace ended `failed` |
| `3` | No workspace `failed`, but at least one ended `blocked` |

- If both 2 and 3 apply, the code is `2`.
- If no workspace was selected, the code is `1`: a gate that checked nothing must not report success.
- `--output json` prints one result object per workspace: `name`, `phase`, `classification`, `blocking[]` (addresses only), `evidence`.

**Evidence.** Evidence files live under `evidence/`, which is gitignored (`.gitignore`, `SECURITY.md`); only their paths go in the manifest.
- For the durable copy a risk reviewer needs, `report` (M4) uploads the redacted pack to an `evidence` container in the platform's own storage account.
- That container has a time-based immutability (WORM) policy, so evidence can't be altered after the fact. It's a plain Azure primitive, per ADR-0005.
- CI artifacts are a convenience copy only; their retention is too short for audit. Each run writes `evidence/<workspace>/<UTC timestamp, ms>-<verify|move>[-N].json`. `-N` is added if two runs collide, so nothing is overwritten. The verify file contains:
- engine name and version, and the groundstate version
- the SHA-256 of `.terraform.lock.hcl` (the provider pins and hashes)
- commit SHA, and `treeDirty` when the checkout had uncommitted changes (so the plan may not match the SHA)
- the backend init bound to (type, storage account, container, key)
- the classification, with addresses and action names only. No resource or output **values** are kept, sensitive or not, which is stricter than redacting the plan JSON (ADR-0004 invariant 4).
- the identity that ran it (client ID, not token)

Evidence files are created with mode `0600` and never overwritten. Before running any engine, `verify run` checks every selected workspace: it's in the manifest, its phase may move to `verified` (§3.1), its directory exists, and the pinned engine binary reports exactly the pinned product (`Terraform` or `OpenTofu`) and version. Any failure there exits `1` and changes nothing. An interrupt (SIGINT/SIGTERM) also exits `1` and records nothing for the interrupted workspace.

### 4.2 `move` rules

`move` writes state only through `terraform state push` (via `terraform-exec`) against the configured `azurerm` backend. That way it inherits Terraform's blob-lease locking and its lineage and serial checks. It never writes the blob directly.

**Working directory.** `move` runs in a scratch directory (`.groundstate/work/<workspace>/`, gitignored) that contains only the generated `backend "azurerm"` block. It never runs in the repo. So `move` doesn't depend on the repo's `cloud {}` block being rewritten first, and `moved` precedes `rewritten` in §3.1. (`state push` from a backend-only directory was sandbox-checked on azurerm, Terraform 1.13.3.)

**Pre-checks**, any of which → `blocked`:
- The source parses as state format version 4.
- The source `terraform_version` ≤ the pinned Terraform CLI.

**Decision table** (S = source, T = current target):

| T exists? | Lineage | Serial | Content | Action |
| --- | --- | --- | --- | --- |
| no | — | — | — | push |
| yes, **empty** (no resources, no outputs) | differs | any | — | push. A same-lineage empty target uses the rows below |
| yes | equal | any | **payload** identical | no-op; phase `moved` (idempotent re-run). Checked before any serial comparison |
| yes | equal | S > T | payload differs | push |
| yes | equal | S = T | differs | refuse → `blocked`; `--force` does **not** override this |
| yes | equal | S < T | — | refuse → `blocked`, unless `--force` |
| yes | differs | any | — | refuse → `blocked`, unless `--force` |

**Payload** means the state JSON minus `serial` (and minus `terraform_version`), normalized and hashed with SHA-256.

**Empty targets.** On azurerm, the first `init` against a missing key **creates** an empty state (serial 1, a fresh lineage), so "T exists? no" practically never happens. An empty state with a foreign lineage holds nothing to lose, so it's treated like a missing one. Terraform's own `state push` makes the same exception. A same-lineage empty target is part of the workspace's own history, so it gets the normal serial rows. Sandbox-checked on azurerm with Terraform 1.13.3 on 2026-12-13; before this row existed, `move` blocked on the foreign lineage.

The idempotency row has to ignore serial. On azurerm, the first push into an empty key **increments the serial**: a source at serial 1 landed as serial 2, while the local backend kept 1. A naive re-run would then hit the `S < T` row and be refused. OpenTofu 1.13.11 bumps the serial on push even on the local backend (CI, 2026-12-13); payload idempotency covers both. Terraform's own `state push` enforces the refusal rows (lower serial, equal serial with different content, differing lineage) over a **non-empty** target, on azurerm and the local backend alike (re-checked 2026-12-13; CI asserts it on both engines with the local backend). Over an **empty** target it accepts any push. groundstate's table is the primary guard and the engine's check is the second layer. `state push` always runs with `-lock=true` (terraform-exec defaults to `-lock=false`) and never with `-force`.

`--force` (**not implemented in M1**: until restore-point recording exists, every forceable refusal ends `blocked`):
- applies to one workspace at a time and can't be combined with a multi-workspace filter
- requires blob versioning to be enabled on the account (§2 of the playbook); if it isn't, `move` refuses
- records the current target blob's **version ID** before pushing, as the restore point. It never copies raw state into `evidence/` (invariant 4).
- records the override, the version ID and the operator in evidence

After a push, `move` re-pulls the state and checks the following before recording `moved`:
- the lineage matches the source
- the serial is ≥ the source serial (exact equality isn't expected on azurerm)
- the payload hash matches the source

### 4.3 `rewrite` rules

`rewrite` edits `<checkout>/<path>/*.tf` with `hclwrite`. It never touches state, and it doesn't commit, push or open a PR in M1; that's left to the operator.

**Precondition:** every selected workspace is planned before anything is written. A workspace whose plan **edits files** must sit inside a git work tree with no uncommitted or untracked changes under its path, so `git diff` reviews the edit and `git checkout -- .` reverts it; otherwise exit `1`. A no-op or blocked result writes nothing and needs no clean tree. So a re-run after an uncommitted rewrite, or after a crash between writing files and saving the manifest, completes as a no-op.

| Config | Result |
| --- | --- |
| one `cloud {}` or `backend "remote"` in a `terraform` block, with a literal `workspaces.name` | replaced **in place** by `backend "azurerm"` (storage account, container, key, `use_azuread_auth = true`). Comments and other content are kept; comments inside the replaced block are dropped |
| no binding, at least one `terraform` block (VCS-driven) | `backend "azurerm"` appended to the first `terraform` block, in file-name order |
| no `terraform` block | `backend.tf` created (blocked if a `backend.tf` already exists) |
| `backend "azurerm"` whose literal account, container and key match the manifest | no-op, phase `rewritten` |
| `backend "azurerm"` that doesn't match, or isn't literal | `blocked` |
| `workspaces.prefix` (remote) or `workspaces.tags` (cloud): one config bound to several HCP workspaces | `blocked`. One azurerm key can't stand for several workspaces; split by hand |
| no `workspaces` block or no literal `name` (workspace chosen at run time via `TF_WORKSPACE`) | `blocked` |
| any `*.tofu` / `*.tofu.json` file (OpenTofu loads these and they override same-named `.tf` files), or a symlinked config file | `blocked` |
| any other backend type, more than one binding, a `*.tf.json` that may hold a `terraform` block, or a file that doesn't parse | `blocked`. Nothing is written |

- Rewritten files must parse before anything is written. Each file is replaced atomically and keeps its mode.
- Golden outputs are checked with `terraform fmt` and `tofu fmt` in CI.
- These still read from HCP, or may be wrong, so they're reported as **warnings** (also in evidence and `-o json`) and not changed:
  - `data "terraform_remote_state"` with `backend = "remote"`
  - `data "tfe_outputs"`
  - a `workspaces.name` that differs from the manifest workspace, which suggests a wrong `path`
- `terraform.workspace` references are not detected. After the move they evaluate to `default`, which shows up as a dirty `verify`.
- Evidence (`-rewrite.json`) records paths, SHA-256 before and after, the replaced block type and warnings. It never includes file contents.
- `--dry-run` prints the new file contents and changes nothing.

### 4.4 `discover` rules (offline, M1)

`discover --repo <checkout>[=<url>] ... [--backups <dir>] [--dry-run]` adds workspaces to an **existing** manifest. It has no `--workspace` filter: it finds workspaces rather than acting on named ones. It never contacts HCP, so it works while HCP is down. The operator writes metadata, engine, source and target first. HCP-mode discover (go-tfe: variable metadata, varsets, VCS links, run triggers) comes later.

**Repos.** Each `--repo` checkout is walked, skipping `.git`, `.terraform`, `node_modules`, `.groundstate` and symlinked directories. A directory whose `*.tf` files hold one `cloud {}` or `backend "remote"` with a literal `workspaces.name` becomes a candidate: `repo` is the origin remote (or the `=<url>` given), normalized to `host/path` with credentials removed. `path` is relative to the checkout; `""` is the checkout root. Without `=<url>`, the checkout must be the root of its git work tree, so a parent repo's origin can't be paired with paths relative to a subdirectory. These are skipped, with a reason:
- `prefix`/`tags`/no-name bindings, several bindings, unparseable files (the same cases `rewrite` blocks, §4.3)
- directories with `*.tf.json`, `*.tofu` or symlinked `*.tf` files, which discover doesn't read
- a derived container/key already used by another workspace (container names fold case and `_`, so `a_b` and `A-B` collide)
- non-HCP backends
- an HCP workspace bound by more than one directory
- a workspace name that is not a valid manifest name

**Backups.** `--backups` is searched recursively, without following symlinks or entering `.terraform/providers` and `.terraform/modules`. Every `*.tfstate`, `*.tfstate.backup` and `*.json` file is read and classified by **content**, not name (`state.Classify`; real-engine fixtures for each kind):

| Kind | Examples | Use |
|---|---|---|
| `state` | `state pull` output, HCP `hosted-state-download-url`, `terraform.tfstate(.backup)`, `errored.tfstate` | pushable by `move` |
| `json-state` | `show -json`, HCP `hosted-json-state-download-url` | no lineage or serial, so never pushable; the workspace is proposed for `reconstruct` |
| `encrypted` | OpenTofu state encryption | not readable; `defer` |
| `backend-config` | `.terraform/terraform.tfstate` | skipped: backend settings, not state |
| `api-response` | a saved HCP/TFE API document | skipped; it may hold signed download URLs, so it is never echoed |
| unknown | corrupt `*.tfstate` | kept, so its workspace is `defer`red rather than looking backup-less; other unknown JSON is ignored |

A file's candidate workspace names are its file-name stem (`W.tfstate`, `W.<anything>.tfstate`, `W.json`), unless the name is generic (`terraform.tfstate`, `errored.tfstate`, `sv-<id>`, `state.json`), then each parent directory, nearest first. It belongs to the first candidate that a scanned directory binds. So `backups/W/sv-….tfstate`, `backups/W/2026-12-01/terraform.tfstate` and `terraform.tfstate.d/W/terraform.tfstate` all attribute to `W`. `--backup W=<file>` maps one file explicitly, replacing any name-based match. Each file is reduced to metadata (kind, lineage, serial, writer version, resource count, payload hash, file SHA-256 and mtime); no values are kept.

**Strategy proposal** (the operator, or `plan`, may change it):

| Backups for the workspace | Proposal |
|---|---|
| none | `reconstruct` |
| one lineage; highest serial unique | `move` from that file (`backup://` inside the manifest dir, else `file://`) |
| lineages disagree | `defer`: a human picks one |
| highest serial appears twice with different content | `defer` |
| only a JSON export | `reconstruct` (the export's addresses and IDs can guide matching later) |
| only encrypted (OpenTofu state encryption) or unusable files | `defer`: decrypt or repair outside groundstate, or reconstruct |

Warnings, which don't change the proposal:
- the backup's writer version is newer than the pinned engine (`move` would block)
- the backup is empty
- two workspaces' chosen backups share a lineage (one is a copy)
- an encrypted, unusable or JSON-export file sat beside a usable one
- the chosen file is `errored.tfstate`, which Terraform writes when it can't save state to its backend, so it may be newer than HCP's last copy

Backup files that no scanned directory binds are listed as **orphans**: VCS-driven workspaces with no `cloud` block, repos not scanned, or files named by ID with no workspace directory above them (use `--backup`).

Not readable by groundstate: a **Terraform Enterprise backup blob** (`/_backup/api/v1/backup`). It is encrypted with the operator's password in an undocumented format and can only be restored into a new TFE installation, from which state can then be pulled.

groundstate reads only the lineage and serial of an encrypted file and never decrypts state. `move` blocks on an encrypted source; decryption support waits on ADR-0006 item 3.

**Writes.** New workspaces are appended at phase `discovered` with container from the workspace name, and key `terraform.tfstate`. Workspaces already in the manifest are not changed, so re-running is safe. The whole manifest must validate before it is saved; validation now also rejects two non-`defer` workspaces on the same container/key. Each added workspace gets `-discover.json` evidence: the candidate, the chosen backup and every backup considered, as metadata only. `--dry-run` prints the proposal and writes nothing; `-o json` includes each candidate's full workspace entry.

**Stale backups.** A backup is a point-in-time copy. After a move, `verify` catches drift made since the backup; that is the intended safety net, not a reason to trust the backup.

### 4.5 `secrets inventory` (ADR-0008, proposed)

`secrets inventory --workspace <name> --checkout <clone>` lists, per workspace, what the pipeline must supply and what must be rotated. It reads the root module (`terraform-config-inspect`), the `*.tfvars`/`*.tfvars.json` files beside it, and the manifest's `stateSource`. It **never reads, keeps or prints a value**: variable defaults and descriptions and tfvars values are never copied, and state is decoded into types with no field for attribute or output values. It changes nothing: not the manifest, not Azure. It writes `-secrets.json` evidence.

| Item | From | Rotation |
|---|---|---|
| declared variable, `sensitive = true` or a secret-like name (`password`, `token`, `api_key`, …) | `variable` blocks | `rotate-at-source`, with a proposed Key Vault secret `<workspace>--<variable>` and `TF_VAR_<variable>` wiring |
| other declared variable with a default or a tfvars entry | `variable` blocks + tfvars | `none`, with a caveat: HCP workspace variables and priority variable sets overwrite `terraform.tfvars` and `*.auto.tfvars`, and TFE ignores `terraform.tfvars` ([HCP variable precedence](https://developer.hashicorp.com/terraform/cloud-docs/variables), doc-checked 2026-12-13) |
| declared variable with no default and no tfvars entry | `variable` blocks | sensitivity **unknown** (its value lived only in HCP, maybe marked sensitive there): `unknown`, re-enter it, and rotate it if it is a credential |
| name set in tfvars but not declared | tfvars | `rotate-at-source` (sensitivity unknown counts as secret) |
| provider credentials (`azurerm`/`azuread`/`azapi` → `ARM_*` and OIDC, plus `github`, `tfe` and others; unlisted providers → `unknown`) | providers | `rotate-in-entra` or `rotate-at-source` |
| data source with `sensitive_attributes` (a secret it read, stored in state) | state | `rotate-at-source` |
| resource with `sensitive_attributes`, or a known secret-bearing type (`random_password`, `tls_private_key`, `azuread_application_password`, storage, Cosmos DB, Redis, ACR keys, …) | state | per type; `unknown` when only `sensitive_attributes` say so. Paths only; index keys render as `[*]` |
| sensitive output | state | `none` (consumers need the new value) |
| the state backup itself | `stateSource` | `protect` |

The report is marked **incomplete** when:
- there's no readable state (missing, JSON export, or encrypted)
- the state was written by Terraform older than 0.15, which has no `sensitive_attributes`
- a tfvars file doesn't parse
- the module calls child modules, which aren't scanned
- `*.tofu` files are present (not read)
- required inputs have no visible source (tfvars passed with `-var-file` from outside the directory aren't read)

A directory with no `*.tf` files, or one that doesn't parse, is refused. Variable type expressions aren't kept, because `optional(T, default)` embeds values. Rotation steps describe the action, not exact `az` commands, which are not yet doc-checked.

Tests feed a marker through every source and assert it reaches no report, table, JSON or evidence. No act-mode: groundstate doesn't rotate, delete credentials or write to Key Vault (ADR-0008 §3).

### 4.6 `secrets entra` (ADR-0008 item 3, proposed)

`secrets entra [--issuer <url>]... [--client-id <id>]... [--subscription <id>]... [--no-managed-identities]` finds, **read-only**, the Entra trust an HCP incident exposes:
- every federated identity credential whose issuer is `https://app.terraform.io`, the manifest's TFE `source.hostname`, or a given `--issuer`
  - on app registrations: one paged Microsoft Graph `GET /applications?$expand=federatedIdentityCredentials`
  - on user-assigned managed identities in each `--subscription` (default: only the manifest's target subscription, so pass every subscription your workloads use): `armmsi`
- any credential whose subject has HCP's shape (`organization:…:project:…:workspace:…:run_phase:…`) whatever its issuer, marked `subject-shape`. This catches other HCP regions and TFE hosts the manifest doesn't name; HashiCorp's own examples build the issuer from `https://${tfc_hostname}`.
- HCP subjects (`organization:…:workspace:<w>:run_phase:…`) mapped back to manifest workspaces
- the password and certificate credentials of those apps and of each `--client-id` (apps HCP used by secret), as key ID, name and expiry only

The report always lists what was **scanned** (app count, each subscription's identity count) and what is **incomplete**. A failing source (Graph 403, one subscription, one identity's credentials) is recorded and the rest is still reported. Only a total failure is an error, so an empty result is never mistaken for a clean tenant.

Graph's `passwordCredentials.hint` (the first three characters of a secret), `secretText` and `keyCredentials.key` are never decoded. `nextLink`s are followed only on the Graph host. Error bodies are not quoted. Auth is `DefaultAzureCredential`, and Graph needs directory read access. Evidence goes to `evidence/_tenant/<ts>-entra.json`. Nothing is deleted or rotated: each item carries the action for a human.

Sandbox-checked 2026-12-13, with an app registration (`app.terraform.io` trust and a dummy secret) and a user-assigned identity (`app.terraform.io` trust):
- both trusts were found and mapped to their workspace
- the secret was listed by key ID
- the live 3-character hint appeared nowhere in the output or evidence
- paging with `$top=1` across three apps returned the same set as the default page size, so real `nextLink`s pass the same-host check
- everything was deleted afterwards

### 4.7 `plan` and `target` rules (M1, check-only)

These two commands take a workspace from `discovered` to `targeted`, so no phase is ever edited by hand.

**`plan [--workspace <name>]... [--strategy <s>] [--dry-run]`** reads only local files and contacts nothing. With no `--workspace`, every workspace is considered. It acts on a workspace that is `discovered` or `planned`, or that plan itself blocked (`lastGoodPhase: discovered`). Anything else is skipped with a note, including a block a later step recorded: that step clears it, and its reason stays. It checks what the strategy needs:

| Strategy | Check | Blocked when |
|---|---|---|
| `move` | the `stateSource` is read and classified (`state.Classify`), the same precheck as §4.2 | the file is missing, is not raw state (a JSON export, an encrypted envelope, or anything unknown), or was written by an engine newer than the pin. `hcp://` sources wait for the HCP adapter |
| `reconstruct` | `scope.resourceGroups` is set | the list is empty. A missing `scope.subscription` is only a note (`--subscription` supplies it) |
| `defer` | none | never; `defer` stops at `planned` |

- Passing → `planned`; otherwise → `blocked` with the reason. A re-run of a planned workspace checks again (idempotent). A failed re-check **revokes** `planned`: `lastGoodPhase` becomes `discovered`, so `target` cannot step past the block.
- **Strategy change.** `--strategy` takes exactly one `--workspace`. It is the one way a workspace goes backwards (§3.1). It sets the strategy and resets the status to `discovered`, then plans as above.
  - It fills `container` and `key` only when they are empty, with the same defaults as `discover`.
  - It is refused for a `verified` workspace.
  - Work already done in the target, such as pushed state or applied imports, is not undone. The next command's own guards decide what happens: `move` compares lineage and serial (§4.2), and `reconstruct --apply-imports` treats addresses already in state as resolved (§5).
- Evidence (`-plan.json`) holds the strategy (and the previous one, after `--strategy`), the container and key, and the source's kind and snapshot metadata (lineage, serial, writer version, hashes). It never holds values. `--dry-run` writes nothing.

**`target [--workspace <name>]... [--dry-run]`** runs in check-only mode in M1.
- It acts on a planned workspace, a targeted one (a re-check), or one that target itself failed or blocked (`lastGoodPhase: planned`). It skips, without contacting Azure:
  - `defer` workspaces
  - anything past `targeted`
  - a block a later step recorded (for example `reconstruct`'s ambiguous matches), whose reason stays

  A `discovered` workspace named with `--workspace` is a usage error: run `plan` first.
- A failed re-check **revokes** `targeted`: `lastGoodPhase` becomes `planned`, so `move` and `reconstruct` cannot step past the block.
- For each workspace it makes one data-plane call with Entra ID (`DefaultAzureCredential`, so `az login` works): list blobs in `<storageAccount>/<container>` with prefix `key`, at most one result. That proves the container exists and the credential holds a data-plane read role (an ARM existence check would not, with shared keys off). It also says whether the key blob already exists and whether it is leased.
- The only storage access the code has is one `List` method, with no method to write, lease or delete (a test checks this). Nothing is created.

| Result | Phase |
|---|---|
| listed | `targeted`, with notes when the key already exists or is leased |
| `ContainerNotFound` | `blocked`: create the container (provisioning is `target --apply`, M2) |
| `AuthorizationPermissionMismatch` | `blocked`: grant a data-plane role (Storage Blob Data Reader to list; the backend needs Contributor) |
| `AuthorizationFailure` | `blocked`: a network rule or a missing role |
| account name doesn't resolve | `blocked` |
| any other service error | `failed`, with the status and error code only; the response body is not quoted |
| no credential, a transport error, or a cancelled context | exit `1`, nothing recorded (the error says nothing about the target) |

- **Unverified**, and listed as such in every result: write and lease access, and access for `target.identity.clientId`. The check runs as whoever runs groundstate, so it says nothing about the pipeline identity. Checking that identity's role assignments comes with M2.
- Evidence (`-target.json`) records the mode (`check-only`), the account, the credential type and `AZURE_CLIENT_ID` when set. It holds no tokens. `--dry-run` checks but records nothing. `target` changes only the `status` of the workspaces it checks.

Sandbox-checked 2026-12-13 on Terraform 1.13.3 and OpenTofu 1.13.11. The storage account had shared keys off, and the operator had Storage Blob Data Contributor. Everything was deleted afterwards. Each engine took one `move` workspace (a local-backend backup) and one `reconstruct` workspace (a resource group and a user-assigned identity) from `discover` to **`verified`** with no phase edited by hand:
- `plan` blocked the reconstruct workspace until `scope.resourceGroups` was added, then planned it.
- `target` blocked both on `ContainerNotFound`. After the containers were created, a re-run recorded `targeted`.
- `move` → `rewrite` → `verify run`, and `reconstruct` → `--apply-imports` (2 imports) → `rewrite` → `verify run`, all reached `verified`.
- A `target` re-run after `verified` skipped both workspaces without contacting Azure.
- No state value appeared in evidence.

Separately:
- An existing key was reported as existing.
- An account name that doesn't resolve was `blocked`.
- A container name deleted seconds earlier stayed `ContainerNotFound`, because Azure briefly refuses to recreate it and `az storage container create` returns `created: false` without failing. `target` correctly did not pass it.

## 5. Reconstruct algorithm (v1)

Builds on proposed [ADR-0007](adr/0007-azure-type-mapping-via-aztft.md). `groundstate reconstruct --workspace <w> --checkout <dir> --subscription <id> [--dry-run]` runs steps 1–4. `--apply-imports`, the one apply ADR-0004 allows, comes in its own change.

- **Scope:** the workspace's `scope.resourceGroups`, in `scope.subscription` or `--subscription`.
  - If both are set they must agree. One flag across workspaces in different subscriptions would otherwise scan the wrong place.
  - One of them is required. An empty scope is refused, never widened, and the backend's subscription is never assumed.
  - Evidence records where the subscription came from.
- **Phase:** generating imports doesn't advance the phase; applying them will. It's valid only where `reconstructed` would be next. Anything that needs a human (ambiguous, missing, inferred, gaps) records `blocked`, with counts in the reason and exit 3. A clean re-run returns a blocked workspace to its last good phase.
- **Writing:** writing the file needs a clean git tree under the workspace path, as for `rewrite`. A re-run with an unchanged result needs neither.

1. **Expected addresses** (`config.ManagedResources`): every managed resource block in the root module, read with `hclsyntax`.
   - `name`, `resource_group_name` and, for child types, the parent's name are kept only when they evaluate to a literal from config alone. Today the only child type is `azurerm_subnet` (`virtual_network_name`). The evaluation can use:
     - literal locals
     - `<type>.<label>.name` of any block with a literal name, declared once, with no `count`/`for_each` and no override; resolved iteratively
     - `count.index`, `each.key` and `each.value`
     - `toset`, `tolist` and `tomap`
   - **Variables are never resolved**: tfvars, the environment and HCP workspace settings can all override a default.
   - `count` and `for_each` expand when literal, and keys are HCL-escaped in addresses. Otherwise the block is reported as missing, with the reason.
   - Child modules, `.tf.json` and `.tofu` files are reported as incomplete.
   - Override files (`override.tf`, `*_override.tf`) are reported as incomplete, and every address they override is left unmatched, because their merge isn't modelled.
   - These are also left unmatched: addresses declared twice, labels that aren't valid identifiers, and `for_each` sets with a null element.
2. **Live resources** (`Graph`, the official `armresourcegraph` client, read-only):
   - It queries `resources` in the listed groups plus the groups themselves from `resourcecontainers`, paged. It errors on a truncated result, and when the rows gathered don't equal the service's `totalRecords`: a dropped page could make a name look unique.
   - Paging checked live: page size 1 over a group with three identities returned the same 4 rows as the default size.
   - Resource group names and the subscription ID are validated before they're quoted into KQL.
   - The `id` column is used verbatim, keeping its casing; it is never rebuilt from the lowercased `resourceGroup` column.
   - It projects `kind` and VM `osType`. When the ID maps to several types, these rule types in or out: Linux/Windows, web/function/logic app, VM OS. A contradiction is never matched. **Unverified:** the `kind` values and the `osType` projection are taken from docs, not from a live web app or VM.
   - Tags are used for matching but never serialised to evidence.
   - **Subnets** come from their VNet's `properties.subnets` (`mv-expand … limit 2000`; the default limit is 128). Each VNet row projects `array_length(properties.subnets)`, and listing fails unless every VNet's subnets were all returned.
     - Union legs must share column types: `int(null)` against a long splits the column into `subnets_int`/`subnets_long` (found live).
   - **Not enumerated:** other child resources (storage containers, Key Vault secrets), role assignments and other extension resources. Their addresses show as missing, and the report says why.
3. **Type mapping** (`Aztft`): `magodo/aztft` with `allowAPI=false`, so it makes no Azure calls and needs no credentials. Probed on aztft v0.3.0:
   - Most IDs map to exactly one type. A storage account maps to `azurerm_storage_account` only: the `…_queue_properties`/`…_table_properties` split needs the API.
   - Web apps and VMs map to several types (Linux/Windows, function/web/logic). The config's type picks among them, and the match carries a note. We expect a wrong pick to show as a replace in `plan`, which `verify` blocks. **Unverified:** not yet run in a sandbox.
   - A type whose import ID needs the API is reported, never guessed.
   - Confirmed from source: with `allowAPI=false`, aztft's resolver, the populate step and the dynamic ID builder never run. aztft does link `azidentity` and 31 ARM client packages, about 14 MB.
   - Resource names keep their case.
4. **Rules**, strongest first. A rule that finds several candidates stops (ambiguous) and never falls through to a weaker one:

   | Rule | Condition | Emitted |
   | --- | --- | --- |
   | `tag` | the live resource's `groundstate:address` tag (tag name case-insensitive) equals the address | yes |
   | `name+parent` | child resource (subnet): literal name, literal parent name (the VNet segment of the live ID) and, when set, literal resource group all equal | yes |
   | `name+resource-group` | literal name and literal resource group both equal (case-insensitive) | yes |
   | `name` | literal name equal, resource group not literal, exactly one live resource of the type has that name | yes |
   | `unique-type` | no literal name; config has exactly one instance of the type and no unexpanded block of it; exactly one live candidate (narrowed by a literal resource group) | **commented out**, for a human to confirm |

   - A pinned parent with no match is missing or ambiguous, never a weaker match.
   - **Child and extension resources** without a pinned parent match by name only as *inferred*, commented out unless tagged. That covers subnets, SQL databases, slots, diagnostic settings and subscription-scope role assignments. Their name is unique only under a parent the config doesn't pin; a subnet `default` exists in every VNet.
   - A live resource tagged for a *different* address is never claimed by a weaker rule.
   - `unique-type` is off whenever anything in the module wasn't read, because "exactly one instance in config" is then unknown.

   A literal name with no live match is **missing**: it never falls back to `unique-type`. Every match is one-to-one. A live ID claimed by two addresses makes both ambiguous. Non-`azurerm` resources (`random_*`, `terraform_data`, `tls_*`) are **gaps**: plan will propose creating them. Unclaimed live resources are **orphans**.
   **Human inputs, applied before any rule:**
   - **Your own `import` blocks** in the module (any `.tf` file except the generated one) resolve their address. Nothing is emitted for it, and it doesn't block.
     - Its ID is claimed, whether it names the live ID or the import ID, so no other address can take that resource.
     - If reconstruct would have matched a different ID, the disagreement is reported (yours wins).
     - A `for_each` import (`to = type.name[each.key]`) resolves every instance of that block, including a block whose instances groundstate can't expand.
     - A static import of one key of an unexpanded block leaves the block missing, with a note, since it can't prove the other keys.
     - Imports whose `to` isn't static, or is in a module, are noted and otherwise ignored.
     - An import targeting no resource in config is a warning.
   - **`scope.exclude`** lists addresses, or block addresses covering every instance, that must not be imported, such as a `random_password` Terraform should recreate.
     - Excluded addresses aren't emitted and don't block reconstruct.
     - `verify` still fails on the resulting `create` (ADR-0004, proposed), so an excluded address can't reach `verified` without a ratified change there.
     - An entry matching nothing is a warning.
   - **Confirmations.** An inferred block a human uncommented in the previous generated file is kept live as `# CONFIRMED`, and no longer blocks, but only if:
     - the same address matches the same import ID on the re-run, and
     - the block sits directly under its `# INFERRED`/`# CONFIRMED` marker. A strong match that weakens to inferred is not a confirmation.

     Anything else is commented out again, with the reason. Commit your edit first: the re-run rewrites the marker, which needs a clean tree.
   - **"Resolved in the latest state"** (an address already in the target backend's state) comes with `--apply-imports`, which reads that state.
5. **Emit** `groundstate_imports.tf`: only `import` blocks, each preceded by its rule. Inferred matches are commented out. Import IDs are quoted by hclwrite, so `${` can't become a template. The file starts with a marker, and a file without the marker is never overwritten. Re-running with the same result writes nothing.
6. **Apply** with `reconstruct --apply-imports` (ADR-0004 invariant 2, proposed). In order:
   1. **Only reviewed content.** The module must be a clean git tree, and the committed `groundstate_imports.tf` must equal what reconstruct generates now. Otherwise run reconstruct without the flag, review, and commit.
   2. **Bind the target.** The phase order puts `reconstructed` before `rewritten`, so the committed backend is still `cloud {}`. groundstate writes `groundstate_backend_override.tf` with the manifest's azurerm backend for the run and removes it afterwards; a stale one carrying its marker is removed first, and a foreign file of that name is refused. Both engines let an override's backend replace a `cloud {}` block (verified on Terraform 1.13.3 and OpenTofu 1.13.11). Init must bind exactly the target (§4.1 backend check), or the workspace fails before any plan.
   3. **Latest state wins.** The target state is read for root-module addresses and their `id` only.
      - An address already in state needs no human, whatever its rule. That covers gaps such as `random_password`, and for an unexpanded block any instance under it.
      - A match whose address is in state under a **different** ID blocks. Both engines silently ignore an import block for an address they already manage, even with another ID (verified on both), so the mismatch would otherwise go unseen.
      - Anything still pending → `blocked`, and nothing is planned.
   4. **Apply only the classified plan.** Plan to a private file and classify it (§4.1).
      - `clean`: already done, nothing applied.
      - `import-only`: apply **that file** (`apply <planfile>`, lock held). No re-plan comes between classify and apply, and both engines reject a saved plan whose state has since changed ("Saved plan is stale", verified).
      - Anything else, including a `create` from a gap or an excluded address: `failed`, nothing applied.
   5. **Re-plan; it must be `clean`.** Then the workspace is `reconstructed`. An apply that left a diff, or a failed apply, is `failed`. State may then hold some imports, and a re-run picks them up through step 3.
   6. **Report leftovers.** Paths left changed are listed for review, typically a `.terraform.lock.hcl` that init created. The next command that needs a clean tree (`rewrite`, or another apply) refuses until it is committed or discarded.
   7. **Plain re-runs.** A plain `reconstruct` (no flag) can't read the target state, so it refuses a `reconstructed` workspace. After a `failed` apply, a clean plain run returns the workspace to its last good phase.

   The override is [ADR-0009](adr/0009-bind-the-target-backend-for-import-with-a-temporary-override-file-before-rewrite.md) (proposed). The alternative is reordering the phases so `rewrite` runs first.

   Evidence holds addresses, IDs, classifications and engine stages, never state values or engine output.

**Sandbox run (2026-12-13, Terraform 1.13.3, azurerm ~> 4.0, deleted afterwards).** The sandbox had:
- a resource group
- a storage account with shared keys off
- a VNet with subnet `default`
- two user-assigned identities via `for_each`, one tagged `groundstate:address`

Results:
- `reconstruct` matched 5 of 6 addresses and generated their 5 import blocks: the group by `name`, the identity by `tag`, and the rest by `name+resource-group`. The subnet was missing, because it isn't enumerated. Exit 3, `blocked`.
- First `plan` on a scratch copy (local backend, plan only): **dirty**. There were 4 clean imports, plus an **update** on the tagged identity (config didn't set the tag, so plan removed it) and a create for the subnet. The tag match's note now says to remove the tag after the file is written.
- After removing the tag and writing the sixth import (the subnet) by hand: the only diff was in the sandbox config itself (`default_outbound_access_enabled`, a newer Azure default), which `verify` exists to catch.
- With that config corrected: **`import-only`, 6 imports, 0 blocking**. Every generated import ID was right.

**Subnet sandbox run (2026-12-14, same versions, deleted afterwards).** The sandbox had a group, VNet `vn-app` with subnets `default` and `data`, an empty VNet, and an identity, with the subscription taken from `scope.subscription`.
- `reconstruct` matched **6 of 6**, both subnets by `name+parent`. Exit 0, nothing hand-written.
- `plan`: after the same `default_outbound_access_enabled` drift in the sandbox config was fixed, **`import-only`, 6 imports, 0 blocking**.
- Paging with page size 1 returned the same 5 rows as the default, and the subnet counts matched.
- First live query: Resource Graph rejected `kind = ''`, because `kind` is a KQL keyword. It now uses `['kind'] = ''`, pinned by a test.

**Apply sandbox run (2026-12-14, both engines, deleted afterwards).** The config had a `cloud {}` block, a group, a VNet with subnet `app`, and an identity. The state went to a separate storage account with shared keys off.
- Terraform 1.13.3 and OpenTofu 1.13.11, each: `reconstruct` 4 of 4 → commit → `--apply-imports`: **4 imports applied; re-plan clean**, `reconstructed`, override removed, new lock file reported.
- An immediate re-run: "no imports pending", nothing applied. Then `rewrite` → `verify run` → **`verified`**. The target state held exactly the 4 addresses.
- Negative run (subnet config missing `default_outbound_access_enabled`): **`failed`, `azurerm_subnet.app: update`, nothing applied**. The target state held 0 resources.

**Corpus** (`internal/reconstruct/match_test.go`): 18 cases, a config-fixture end-to-end test, and render tests. Each safety rule was mutation-checked against it:
- one-to-one matching
- unique-type preconditions, including being off for an incomplete module
- RG narrowing
- no fall-back after a literal miss
- duplicate tags, and a contradicting tag
- name in the wrong RG
- child resources inferred
- inferred matches commented out
- name comparison
- override, duplicate and null-key blocks unmatched
- never overwriting a foreign file

## 6. Architecture

- **Language:** Go (see [ADR-0002](adr/0002-implementation-language-go.md)).
- **Layout:**

  ```bash
  cmd/groundstate/          # cobra entrypoint
  internal/cli/             # one file per command
  internal/manifest/        # types, strict load/save, phase graph (§3.1)
  internal/discover/        # offline discover: repo scan + backup matching (§4.4)
  internal/source/offline/  # read state backups
  internal/state/           # classify state, §4.2 move decision table, engine-version check
  internal/engine/          # run the pinned terraform/tofu binary (terraform-exec)
  internal/target/azure/    # backend block, container check (§4.7)
  internal/config/          # what a root module declares (terraform-config-inspect)
  internal/reconstruct/     # Resource Graph lister, aztft mapping, matcher, import emitter (§5)
  internal/rewrite/         # hclwrite edits (§4.3)
  internal/verify/          # plan classification, zero-diff gate (§4.1)
  internal/evidence/        # value-free evidence files
  internal/secrets/         # names-only inventory (§4.5)
  internal/entra/           # read-only federated credential scan (§4.6)
  # planned, not built:
  internal/source/hcp/      # go-tfe adapter (HCP-mode discover, hcp:// sources)
  internal/pipeline/        # GH Actions / ADO templates (M2)
  ```

- **Key dependencies (in use):** `hashicorp/hcl/v2` (`hclwrite`), `hashicorp/terraform-exec`, `hashicorp/terraform-json`, `hashicorp/terraform-config-inspect`, `magodo/aztft` (ID→type mapping, ADR-0007), the Azure SDK for Go (`azidentity`, `armresourcegraph`, `armmsi`, `azblob`), and `spf13/cobra`. `opentofu`/`terraform` binaries run through `terraform-exec` (ADR-0006).
- **Planned:** `hashicorp/go-tfe` (HCP mode) and `google/go-github` (opening rewrite PRs).
- **Distribution:** GoReleaser → GitHub Releases on version tags, with signed checksums and SBOMs ([releasing.md](releasing.md)). **Planned:** Homebrew tap, winget.

## 7. Testing strategy

- Unit: manifest round-trip, HCL rewrite golden files, matcher fixtures. CI also runs an engine job on Terraform 1.13.3 and OpenTofu 1.13.11.
- Manual: [walkthrough.md](walkthrough.md), in an Azure sandbox. Last run 2026-12-14 on Terraform 1.13.3: both workspaces reached `verified`.
- Integration: a throwaway HCP Terraform org and Azure subscription; tagged CI job, manual trigger.
- E2E acceptance: a sample estate (approximately 10 workspaces with modules, `for_each`, and a remote-state dependency) migrated end to end, which must reach `verified` for all.

## 8. Milestones

| Milestone | Contents | Exit criteria |
| --- | --- | --- |
| M0 | Playbook published; repo scaffold; ADRs 0001–0005 | Playbook validated in a sandbox |
| M1 (spike, ~2 weeks) | `discover` (offline + HCP), manifest, `rewrite`, `move`, `verify` | One sample workspace reaches `verified` (met 2026-12-13, offline discover; see below) |
| M2 | `target` (backend + federated identity + GH Actions) | Pipeline-run plan exit 0 |
| M3 | `reconstruct` v1 + matcher corpus | ≥80% auto-match on the sample estate, zero false matches |
| M4 | `report` evidence pack; ADO pipelines | Reviewed by one design partner's risk function |

**Go/no-go after M1:** 2–3 design partners committed.

**Command status (2026-12-14).** "Live" means run against a real Azure sandbox with Terraform 1.13.3, and with OpenTofu 1.13.11 where noted. The latest live run is [walkthrough.md](walkthrough.md) (Terraform).

| Command | Built | Live-tested | Notes |
| --- | --- | --- | --- |
| `manifest validate` | yes | yes | |
| `discover` (offline) | yes | yes, both engines | HCP mode not built |
| `plan` | yes | yes, both engines | |
| `target` (check-only) | yes | yes, both engines | permission-denied (403) cases tested with fakes only |
| `target --apply` | no | — | M2, waits on the ADR-0004 question in §9 |
| `move` | yes | yes, both engines | `--force` not built |
| `rewrite` | yes | yes, both engines | working-tree edit only, no PR |
| `verify run`, `verify classify` | yes | yes, both engines | |
| `reconstruct`, `--apply-imports` | yes | yes, both engines | M3 scope, built early for the HCP outage. Matcher corpus and the ≥80% target not measured |
| `secrets inventory`, `secrets entra` | yes | yes | ADR-0008 (proposed). Report only, never rotates |
| `report` | no | — | M4 |

**M1 exit run (2026-12-13, Terraform 1.13.3, Azure sandbox, deleted afterwards).** The workload was a real `azurerm_resource_group` plus `terraform_data`, applied on a local backend to stand in for an HCP backup (serial 3). The repo carried a `cloud {}` binding, an origin remote, and a second HCP-bound directory with no backup.
- `discover` proposed `move` from the backup for the first workspace and `reconstruct` for the second.
- `move` reported moved, then moved again as an idempotent re-run ("target already holds this state").
- `rewrite` replaced the binding in place.
- `verify run` reached **`verified`** (clean). This meets the M1 exit criterion except HCP-mode `discover`, which was waiting for HCP to be reachable. HCP Terraform was restored on 2026-12-14; HCP mode is still not built.
- A tag added to the resource group in Azure after the backup made `verify` fail with exit 2, naming `azurerm_resource_group.app`. This is the stale-backup safety net.

Gaps found:
- Nothing advanced `discovered` → `targeted` or created the container; both were done by hand. `plan` and check-only `target` now cover the phases (§4.7). Creating the container is still manual (`target --apply`, M2).
- A comment above the replaced block ("State lives in HCP Terraform.") was kept and is now false. `rewrite` now warns with the file and line of each comment in a rewritten file that names HCP Terraform (HCP, Terraform Cloud/Enterprise, TFC, TFE, app.terraform.io). It keeps the comment, which is the author's text, and the warning does not quote it.
- `discover` named the container after the workspace (`payments-prod`); the spec example uses a shared container with per-workspace keys (open decision).

## 9. Open questions

- Private module registry: out of scope, or a simple "mirror to a Git tag / Azure Artifacts" helper?
- Multi-cloud workspaces (AWS/GCP resources alongside Azure) — report only?
- ADR-0004 invariant 3 lists `update`/`replace`/`delete`. §4.1 also blocks `create` and `forget`. Confirm the allowlist reading, or amend through a superseding ADR.
- `target --apply` (M2) provisions backend resources. Is that inside invariant 2's "only `apply` an import-only plan"? Proposed reading: invariant 2 governs the *migrated workspaces'* state. Bootstrapping the backend is a separate, explicitly flagged operation with its own state.
