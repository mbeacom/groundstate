# Playbook: run Terraform on Azure without HCP Terraform

**Audience:** platform/infra teams whose Terraform workspaces live in HCP Terraform (formerly Terraform Cloud) and who need to make safe production changes on Azure *now*, with or without access to their HCP-hosted state.

**Outcome:** each workspace runs from an `azurerm` backend you own, through a pipeline you own, authenticated with federated identity, and reaches a zero-diff `terraform plan` before anyone applies.

> Status: draft v0.1. Every command below must be validated in a throwaway subscription before publishing. Items marked **VERIFY** are unconfirmed.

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
| CI artifacts / logs | Some pipelines archive plan/state JSON. |
| HYOK (hold-your-own-key) users | Encrypted state may be recoverable with your KMS key. **VERIFY** retrieval path. |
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

- Entra **federated identity credentials** with issuer `https://app.terraform.io` (HCP dynamic provider credentials) → list and disable until service and trust are re-established.

  ```sh
  # per app registration / managed identity — VERIFY exact az syntax
  az ad app federated-credential list --id <appId> \
    --query "[?issuer=='https://app.terraform.io']"
  ```

- RBAC assignments for those identities → review scope; least-privilege on re-enable.

### Secrets inside state

State can contain values Terraform *created*: DB admin passwords, storage keys, `random_password` results, generated certificates. Rotate them at the resource, then update config/state so Terraform doesn't fight you later.

### Hunt

Check Entra sign-in logs, Azure Activity Log, and network logs for the indicators published in HCSEC-2026-64 and for unusual ARM activity from identities HCP used.

## 2. Stand up the target backend

One storage account per environment tier (or per business unit), owned by the platform team.

Baseline controls:

- Blob versioning **on**, container + blob soft delete **on** (≥30 days)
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
    resource_group_name  = "rg-tfstate-prod"
    storage_account_name = "sttfstateprod001"
    container_name       = "payments-core"
    key                  = "prod.terraform.tfstate"
    use_azuread_auth     = true
    use_oidc             = true # in CI
  }
}
```

State locking uses native blob leases — no extra table/DB needed.

Bootstrap the backend itself with a small separate Terraform root (local state, committed encrypted or stored as an artifact) or Bicep. Don't make the backend depend on the thing it backs.

## 3A. Restore — state copy available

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
- If the backup is stale, the plan shows drift (real changes made after the backup). Reconcile each diff deliberately: update config, `import`, or `state rm`. Never blanket-apply.

## 3B. Reconstruct — no state

Goal: rebuild state that maps **your existing config's addresses** to live Azure resource IDs. Do not adopt generated config wholesale — your config is the source of truth.

1. **Discover live resources** in scope (resource group, tag, or subscription):

   ```sh
   # aztfexport in mapping-only mode — VERIFY flags for your version
   aztfexport resource-group rg-payments-prod \
     --non-interactive --generate-mapping-file
   ```

   This yields resource IDs and suggested Terraform types/addresses without writing config into your repo.

2. **Write import blocks** aligned to your config (Terraform ≥ 1.5):

   ```hcl
   import {
     to = module.app.azurerm_linux_web_app.this
     id = "/subscriptions/.../resourceGroups/rg-payments-prod/providers/Microsoft.Web/sites/app-payments-prod"
   }
   ```

   Handle `count`/`for_each` explicitly (`to = azurerm_subnet.this["app"]`). Newer aztfexport versions can emit import blocks directly (**VERIFY** `--generate-import-block`), but addresses still need remapping to your modules.

3. **Plan, don't apply:**

   ```sh
   terraform init -reconfigure
   terraform plan -out=reconstruct.tfplan
   ```

   Iterate until the plan shows **only imports and no changes**. Treat every `update`, and especially every `replace`/`destroy`, as a mapping bug or real drift to investigate.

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
  terraform show -json hcp.tfstate   | jq '[.values..resources?[]?.address] | sort' > a
  terraform show -json azure.tfstate | jq '[.values..resources?[]?.address] | sort' > b
  diff a b
  ```

  Lineage and serial will differ; that's expected. Pick one state as authoritative per workspace — do not merge.
- Only delete HCP workspaces once your retention/audit requirements are met.

## Open questions

- HYOK state recovery path — documented anywhere?
- Exact aztfexport flags for mapping-only + import-block output in current release
- Does HCP's restoration change the federated-credential issuer or audience?
