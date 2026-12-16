# Playbook: run Terraform on Azure without HCP Terraform

**Audience:** platform/infra teams whose Terraform workspaces live in HCP Terraform (formerly Terraform Cloud) and who need to make safe production changes on Azure *now*, with or without access to their HCP-hosted state.

**Outcome:** each workspace runs from an `azurerm` backend you own, through a pipeline you own, authenticated with federated identity, and reaches a zero-diff `terraform plan` before anyone applies.

> Status: draft v0.2. Every command below must be validated in a throwaway subscription before publishing.
>
> - **VERIFY** means unconfirmed. The text describes what still has to be checked in a live sandbox.
> - **Doc-checked** means the command matches current official documentation (source and date given) but hasn't yet been run in a sandbox.
> - **Sandbox-checked** means the command was run end to end in a throwaway subscription. The versions used were Terraform 1.13.3, azure-cli 2.90.0 and aztfexport v0.21.0, with the azurerm provider 5.11.0 as aztfexport pinned it, on 2026-12-13. Per `AGENTS.md`, this is what removes a **VERIFY** marker.

---

## 0. Triage (first hour)

Build a workspace inventory **from sources you control**, since the HCP Terraform UI/API may be unavailable:

- Repos containing `cloud {}` or `backend "remote" {}` blocks → `rg -l 'cloud\s*\{|backend\s+"remote"'`
- CI definitions that call `terraform` against `app.terraform.io`
- Billing/RUM exports, CMDB, or architecture docs listing workspaces

For each workspace, record: repo + path, owning team, target subscription(s), criticality, and **whether any copy of state exists**.

Places a state copy may exist:

| Source | Notes |
| --- | --- |
| Prior `terraform state pull` backups | Best case. Check lineage/serial. |
| HCP state-version downloads | Use the **raw** state (`hosted-state-download-url`). The JSON download (`hosted-json-state-download-url`, the `show -json` shape) has no lineage or serial and can't be pushed. Doc-checked: [state versions API](https://developer.hashicorp.com/terraform/cloud-docs/api-docs/state-versions), 2026-12-13. A saved API response is not state, and its signed URLs should be treated as secrets. |
| `errored.tfstate` | Terraform writes this to the working directory when it can't save state to its backend, for example a run that lost HCP mid-apply. It is raw state, and may be newer than HCP's last copy. |
| CI artifacts / logs | Some pipelines archive plan/state JSON. A **saved plan file (`.tfplan`) holds every input variable value in plaintext, sensitive ones included** (checked on Terraform 1.13.3). It isn't state, but it's a secret to rotate and protect. |
| Terraform Enterprise backups | The `/_backup/api/v1/backup` blob is encrypted with your password and only restores into a new TFE installation. Restore it to a temporary TFE, then `state pull` from there. |
| HYOK (hold-your-own-key) users | **Treat as unavailable while HCP Terraform is down; plan for Path B.** HCP Terraform stores both the encrypted data key (DEK) and the encrypted state, and decrypted state can only be downloaded through the HCP Terraform API or CLI, via your HCP agent and KMS. Your KMS key alone recovers nothing. Doc-checked: [HYOK concepts](https://developer.hashicorp.com/terraform/cloud-docs/hold-your-own-key/concepts), 2026-12-13. |
| Vendor support | Reports exist of HashiCorp/IBM support sending state on request. Unconfirmed in the bulletin; do not plan around it. |
| `.terraform/` on laptops | With a `cloud` block this holds no state. Do not count on it. |

Classify each workspace:

- **Path A — state copy available** → restore (§3A)
- **Path B — no state** → reconstruct (§3B)
- **Path C — can wait** → freeze; no changes until HCP returns or you have capacity

Prioritize by criticality × change urgency, not by count.

## 1. Contain (in parallel with §0)

Assume anything HCP Terraform held may be exposed.

### Credentials stored in HCP Terraform

- Workspace variables and variable sets (sensitive or not) — rotate every secret.
- Service principal client secrets → rotate; prefer replacing with federated credentials (§2).
- VCS OAuth connections / GitHub App installs → revoke and re-issue.
- Team, org, user, and agent pool tokens → revoke.

### Trust relationships pointing at HCP Terraform (Azure-specific)

- Entra **federated identity credentials** (FICs) trusting HCP dynamic provider credentials → list, export, and **delete** them until service and trust are re-established.
  - The issuer is `https://app.terraform.io` (no trailing slash) for HCP Terraform. For Terraform Enterprise it's your TFE hostname.
  - Subjects look like `organization:<org>:project:<project>:workspace:<ws>:run_phase:plan|apply`.
  - FICs have no disabled state; the CLI offers only create, list, show, update and delete. Save the JSON first so you can recreate them exactly.

  ```sh
  # App registrations (--id accepts appId, identifierUri, or object id)
  az ad app federated-credential list --id <appId> \
    --query "[?issuer=='https://app.terraform.io']" -o json > fic-<appId>.json
  az ad app federated-credential delete --id <appId> \
    --federated-credential-id <fic-name-or-id>

  # User-assigned managed identities use a different command group
  az identity federated-credential list \
    --identity-name <uami-name> --resource-group <rg> \
    --query "[?issuer=='https://app.terraform.io']" -o json > fic-<uami-name>.json
  az identity federated-credential delete --yes \
    --identity-name <uami-name> --resource-group <rg> --name <fic-name>
  ```

  The commands above need the app or identity name up front. To find them all at once, `groundstate secrets entra --manifest groundstate.yaml` lists every app registration and user-assigned identity (in the target subscription) with an HCP/TFE trust, maps subjects to workspaces, and lists those apps' secret and certificate key IDs. It is read-only and never prints secret material. Use its output to drive the `list`/`delete` commands here.

  Sandbox-checked. The issuer filter returned only the HCP credential and excluded a GitHub Actions credential on the same app. Delete by FIC *name* works for both app registrations and UAMIs. The UAMI delete prompts for confirmation unless `--yes` is passed.

  Sources:
  - [az ad app federated-credential](https://learn.microsoft.com/cli/azure/ad/app/federated-credential)
  - [Configure a user-assigned managed identity to trust an external IdP](https://learn.microsoft.com/entra/workload-id/workload-identity-federation-create-trust-user-assigned-managed-identity)
  - [HCP Terraform: Azure dynamic credentials](https://developer.hashicorp.com/terraform/cloud-docs/workspaces/dynamic-provider-credentials/azure-configuration)

  To find every app that trusts HCP, loop over `az ad app list --all --query "[].appId" -o tsv`.

- RBAC assignments for those identities → review scope; least-privilege on re-enable.

### Secrets inside state

State can contain values Terraform *created*: DB admin passwords, storage keys, `random_password` results, generated certificates. Rotate them at the resource, then update config/state so Terraform doesn't fight you later.

### Hunt

Check Entra sign-in logs, Azure Activity Log, and network logs for the indicators published in HCSEC-2026-64 and for unusual ARM activity from identities HCP used.

## 2. Stand up the target backend

One storage account per environment tier (or per business unit), owned by the platform team.

Baseline controls:

- Blob versioning **on**, container + blob soft delete **on** (≥30 days)
- A lifecycle management rule that deletes old blob *versions* after your retention period. Every state lock and unlock writes blob metadata, which creates a new version: a handful of operations produced 15 versions in the sandbox.
- `allowSharedKeyAccess = false`; Entra auth only
- Public network access disabled + private endpoint (or tight IP rules for bootstrap)
- Customer-managed key if your policy requires it
- Resource lock (`CanNotDelete`) on the account
- Diagnostic logs → Log Analytics
- RBAC: pipeline identity gets **Storage Blob Data Contributor** scoped to its container only

Backend block (replaces `cloud {}`):

```hcl
terraform {
  backend "azurerm" {
    resource_group_name  = "rg-tfstate-prod" # optional with Entra auth; kept for readability
    storage_account_name = "sttfstateprod001"
    container_name       = "payments-core"
    key                  = "prod.terraform.tfstate"
    use_azuread_auth     = true # Entra ID data-plane auth; no storage account keys
  }
}
```

Authentication notes. Sources: the [azurerm backend docs](https://developer.hashicorp.com/terraform/language/backend/azurerm) and [Learn: Terraform state with azd](https://learn.microsoft.com/azure/developer/azure-developer-cli/use-terraform-for-azd#enable-remote-state). Sandbox-checked: `init`, `state push`/`pull` and locking all work with this block, using `az login` on an account with `allowSharedKeyAccess = false`, and without `resource_group_name`.

- `use_azuread_auth = true` (env `ARM_USE_AZUREAD`) is what selects Entra ID auth to blob storage. OIDC on its own doesn't select it. Without it, the backend may try to fetch an account key, which fails once `allowSharedKeyAccess = false`.
- **Don't commit `use_oidc = true`**, because it would also apply on laptops. Set it in CI only:
  - `ARM_USE_OIDC=true`
  - `ARM_CLIENT_ID=<app or UAMI client id>`
  - `ARM_TENANT_ID=<tenant id>`
  - GitHub Actions supplies the token request URL and token automatically. On Azure DevOps, also set `ARM_ADO_PIPELINE_SERVICE_CONNECTION_ID` (block argument `ado_pipeline_service_connection_id`). The backend docs also show `oidc_azure_service_connection_id`, but Terraform 1.13.3 rejects it as `Unsupported argument` (sandbox-checked). The OIDC token exchange itself can only be tested in a real pipeline, so it's covered in §4.
- **OpenTofu:** the same block works. The ADO argument is named `ado_service_connection_id` there, so set the env var `ARM_ADO_PIPELINE_SERVICE_CONNECTION_ID` (read by both engines) rather than either argument. If you use OpenTofu state encryption, supply `TF_ENCRYPTION` from Key Vault at run time; without the key, the state is unreadable. Sandbox-checked with OpenTofu 1.13.11 on 2026-12-13: the block above (Entra auth via `az login`, shared-key access disabled) works for `init`, `state push`/`pull`, locking and `plan`. The ADO argument and state encryption are Doc-checked only, against the [OpenTofu azurerm backend](https://opentofu.org/docs/language/settings/backends/azurerm/) and [state encryption](https://opentofu.org/docs/language/state/encryption/) docs. **VERIFY** state encryption in a sandbox.
- Locally, `use_cli` / `az login` works with the same block.
- Required role: **Storage Blob Data Contributor** on the container. `subscription_id` and a `Reader` role on the account are only needed if you set `lookup_blob_endpoint = true` (Azure DNS zone endpoints).

State locking uses a blob lease, so no extra table or DB is needed. Sandbox-checked: with a lease held on the state blob, `state push` failed with `Error acquiring the state lock … state blob is already locked`. [Learn: state locking](https://learn.microsoft.com/azure/developer/terraform/store-state-in-azure-storage#4-understand-state-locking).

Bootstrap the backend itself with a small separate Terraform root (local state, committed encrypted or stored as an artifact) or Bicep. Don't make the backend depend on the thing it backs.

## 3A. Restore — state copy available

> The CLI automates this path: `groundstate move`, then `rewrite`, then `verify run`. It applies the lineage and serial checks below and records evidence. See [walkthrough.md](walkthrough.md) §6. The manual steps below still work without it.

```sh
# 1. Swap cloud {} for backend "azurerm" {} in config (see §2)
# 2. Point at the new backend WITHOUT trying to contact app.terraform.io
terraform init -reconfigure
# 3. Inspect before pushing
jq '{lineage, serial, terraform_version}' backup.tfstate
# 4. Push
terraform state push backup.tfstate
# 5. Acceptance gate
terraform plan -detailed-exitcode   # exit 0 == no changes
```

Notes:

- Use `-reconfigure`, not `-migrate-state`. Terraform cannot migrate directly out of a `cloud` block, and the source is unreachable anyway.
- `terraform state push` refuses if the destination's lineage differs, or if the destination's serial is higher than the backup's. It also refuses an equal serial with different content. All three refusals were sandbox-checked on the azurerm backend. `-force` disables these checks and overwrites the destination. **Never use `-force` here.** A refusal means the target already holds other or newer state, so stop and investigate. [Terraform: state push](https://developer.hashicorp.com/terraform/cli/commands/state/push).
- The backup's `terraform_version` must be ≤ the Terraform CLI you're running.
- On azurerm, the first push into an empty key **increments the serial** (a backup at serial 1 lands as serial 2; the local backend keeps 1). Pushing the same backup again is therefore refused as `cannot import state with serial 1 over newer state with serial 2`. That's harmless, not an error to force past: compare `terraform state pull | jq '{lineage, resources}'` with the backup to confirm it's already there.
- If the backup is stale, the plan shows drift (real changes made after the backup). Reconcile each diff deliberately: update config, `import`, or `state rm`. Never blanket-apply.

## 3B. Reconstruct — no state

> The CLI automates the match and import: `groundstate reconstruct`, then `reconstruct --apply-imports`, which applies only an import-only plan. It covers resources in the listed resource groups. See [walkthrough.md](walkthrough.md) §7 and spec §5 for what it can't match.

Goal: rebuild state that maps **your existing config's addresses** to live Azure resource IDs. Do not adopt generated config wholesale — your config is the source of truth.

1. **Discover live resources** in scope (resource group, tag, or subscription):

   ```sh
   # aztfexport mapping-only mode. Flags must come BEFORE the scope argument.
   out="$(mktemp -d)"   # aztfexport refuses a non-empty output dir in non-interactive mode
   aztfexport resource-group --non-interactive --generate-mapping-file \
     --output-dir "$out" rg-payments-prod
   # → "$out/aztfexportResourceMapping.json"
   ```

   - `aztfexportResourceMapping.json` lists, per resource, the Azure `resource_id`, the suggested `resource_type`, and a placeholder `resource_name`.
   - One Azure ID can map to **several** Terraform types. For example, a storage account maps to `azurerm_storage_account`, `…_queue_properties` and `…_table_properties`.
   - The output dir also gets `provider.tf`, `terraform.tf`, `.terraform/` and `aztfexportSkippedResources.txt`, but no state and no resource config.
   - Flags placed after the resource group name aren't parsed as flags. The old form of this command failed with `More than one resource groups specified`.
   - `--generate-mapping-file` (`-g`) requires `--non-interactive` (`-n`).
   - A non-empty output dir fails with `the output directory … is not empty`.

   Sandbox-checked. Sources: [Learn: customized resource selection](https://learn.microsoft.com/azure/developer/terraform/azure-export-for-terraform/select-custom-resources#using-a-mapping-file) and the aztfexport v0.21.0 source.

2. **Write import blocks** aligned to your config (Terraform ≥ 1.5):

   ```hcl
   import {
     to = module.app.azurerm_linux_web_app.this
     id = "/subscriptions/.../resourceGroups/rg-payments-prod/providers/Microsoft.Web/sites/app-payments-prod"
   }
   ```

   Handle `count`/`for_each` explicitly (`to = azurerm_subnet.this["app"]`).

   aztfexport v0.13 and later, with Terraform 1.5 and later, can draft the import blocks for you. `--generate-import-block` writes an `import.tf` alongside the mapping file.

   ```sh
   out="$(mktemp -d)"
   aztfexport resource-group --non-interactive --continue --hcl-only --generate-import-block \
     --output-dir "$out" rg-payments-prod
   echo "exit=$?"   # check it: a failed export can still leave partial files behind
   ```

   - **`--hcl-only` is required.** Without it, `--generate-import-block` *also imports into a local `terraform.tfstate`* (sandbox-checked). With it, you get `import.tf` plus generated `main.tf` and no state.
   - **`--continue` (`-k`) is needed** when a storage account has `allowSharedKeyAccess = false`, which is your own §2 baseline. Importing `azurerm_storage_account_queue_properties` / `…_table_properties` fails with `403 Key based authentication is not permitted`, and without `-k` aztfexport exits 1 and writes no `main.tf`.
   - With `-k`, check `aztfexportSkippedResources.txt` and the log. `import.tf` can still hold blocks for the types that failed (6 import blocks vs 4 resources in the sandbox), so delete those blocks.
   - Run it into an empty scratch directory, never your repo. Discard the generated `.tf` config.
   - Copy only the `id` values into your own import blocks, with `to` remapped to your module addresses.

   Sandbox-checked. Source: [Learn: using Terraform import blocks](https://learn.microsoft.com/azure/developer/terraform/azure-export-for-terraform/select-custom-resources#using-terraform-import-blocks). Pin the aztfexport version you validate with; flag behaviour has changed across releases.

3. **Plan, don't apply:**

   ```sh
   terraform init -reconfigure
   terraform plan -out=reconstruct.tfplan
   ```

   Iterate until the plan shows **only imports and no changes** (`Plan: N to import, 0 to add, 0 to change, 0 to destroy.`). Treat every `update`, and especially every `replace`/`destroy`, as a mapping bug or real drift to investigate. Imports can carry an `update` too ("import and update"), and that counts as a change.

   Don't use `-detailed-exitcode` as the gate here: an import-only plan returns **2**, the same as a plan with changes (observed on Terraform 1.13.3). Check the plan JSON instead:

   ```sh
   terraform show -json reconstruct.tfplan \
     | jq '[(.resource_changes // [])[] | select(.change.actions != ["no-op"] and .change.actions != ["read"])] | length'
   # must print 0
   ```

4. **Apply the import-only plan** to write state, then confirm with `terraform plan -detailed-exitcode` → 0.

5. **Remove import blocks** (or keep them in a dated commit for audit).

Known hard cases:

- Resources not supported by import, or by aztfexport → manual `terraform import` or accept as unmanaged for now.
- Generated secrets (`random_password`, `tls_private_key`): values aren't recoverable from Azure. Import with the known value if you have it, otherwise rotate and let Terraform own the new value.
- Non-Azure providers in the same workspace (GitHub, Datadog, Cloudflare): need their own import path.
- Data sources and `terraform_remote_state` references to other HCP workspaces → repoint to the new backend's keys.

## 4. Pipeline

Minimum viable GitHub Actions shape:

- `azure/login` with OIDC; federated credential subject scoped to `repo:<org>/<repo>:environment:<env>`
- `plan` on pull request, posted as a PR comment
- `apply` on merge to `main`, gated by a GitHub **environment** with required reviewers
- `concurrency: tfstate-<workspace>` so only one run touches a state at a time
- Pin Terraform and provider versions; commit `.terraform.lock.hcl`

Sensitive variables come from Key Vault (or GitHub environment secrets) — never from repo files.

Azure DevOps equivalent: workload identity federation service connection + environment approvals.

## 5. Cut over and verify

Per workspace, done means:

- [ ] State in `azurerm` backend, versioning on
- [ ] Pipeline identity is federated, least-privilege
- [ ] `terraform plan -detailed-exitcode` → 0 from the pipeline (not a laptop)
- [ ] All secrets from §1 rotated
- [ ] Old `cloud {}` block removed from `main`
- [ ] Evidence captured: plan output, commit SHA, timestamp, approver

## 6. When HCP Terraform comes back

- **Lock** every migrated workspace in HCP Terraform immediately to prevent dual writes.
- Pull authoritative state for reconstructed workspaces and compare resource sets:

  ```sh
  terraform show -json hcp.tfstate   | jq '[.values | .. | .resources? // empty | .[].address] | sort' > a
  terraform show -json azure.tfstate | jq '[.values | .. | .resources? // empty | .[].address] | sort' > b
  diff a b
  ```

  Lineage and serial will differ; that's expected. Pick one state as authoritative per workspace — do not merge.
- Only delete HCP workspaces once your retention/audit requirements are met.

## Open questions

- OIDC from a real pipeline (GitHub Actions and Azure DevOps) against this backend hasn't been exercised yet. That needs a pipeline run, planned for M2.
- Does HCP's restoration change the federated-credential issuer or audience? Today the documented values are issuer `https://app.terraform.io` and default audience `api://AzureADTokenExchange`.
