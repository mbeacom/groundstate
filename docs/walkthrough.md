# Walkthrough: try groundstate end to end in a sandbox

This walkthrough takes two sample workspaces from an HCP Terraform binding to `verified` on an `azurerm` backend, using only what exists today (M1). HCP is never contacted, so it works while HCP is unreachable.

- **`app`** has a state backup. It takes the **move** path: `discover → plan → target → move → rewrite → verify`.
- **`net`** has no state copy, but its resources exist in Azure. It takes the **reconstruct** path: `discover → plan → target → reconstruct → reconstruct --apply-imports → rewrite → verify`.

No step edits a phase by hand. The manifest's `status` records progress, and every step writes value-free evidence under `evidence/`.

It takes about 20 minutes. It costs a few cents: one storage account and one managed identity, which you delete at the end.

## 0. Prerequisites

- **Go** 1.27.5 or later, matching `go.mod`.
- **An engine:** Terraform **1.13.3** or OpenTofu **1.13.11**. groundstate refuses any other version (spec §3.1, "Engines").
- **Azure CLI**, logged in (`az login`) to a **sandbox** subscription where you may create resource groups, storage accounts and role assignments. You need Owner, or Contributor plus User Access Administrator.
- **`git`**.

Build the CLI from your clone of this repo. `bin/` is gitignored.

```bash
cd /path/to/your/groundstate/clone
go build -o bin/groundstate ./cmd/groundstate
export GS=$PWD/bin/groundstate
$GS version
```

Do the rest in a scratch directory **outside** the repo. State, evidence and the manifest then never land in a commit.

```bash
export WT=$(mktemp -d)/gs-walkthrough && mkdir -p "$WT" && cd "$WT"
export ENG=terraform VER=1.13.3     # or: ENG=tofu VER=1.13.11
$ENG version                        # must print exactly $VER
```

## 1. Sandbox in Azure

You create two resource groups:
- the **workload** group, which `net` will reconstruct. It holds one user-assigned identity.
- the **state** group, which holds the backend storage account. Shared keys are off and access is through Entra ID only.

You also give yourself the data-plane role on the storage account.

```bash
export ARM_SUBSCRIPTION_ID=$(az account show --query id -o tsv)
export TENANT_ID=$(az account show --query tenantId -o tsv)
SUF=$(openssl rand -hex 3)
export RG=rg-gs-sbx-$SUF SRG=rg-gs-state-$SUF SA=stgsstate$SUF

az group create -n "$RG"  -l centralus --tags purpose=groundstate-sandbox -o none
az group create -n "$SRG" -l centralus --tags purpose=groundstate-sandbox -o none
az identity create -g "$RG" -n mi-api -l centralus -o none
az storage account create -g "$SRG" -n "$SA" -l centralus --sku Standard_LRS --kind StorageV2 \
  --allow-shared-key-access false --allow-blob-public-access false --min-tls-version TLS1_2 -o none
az role assignment create --assignee-object-id "$(az ad signed-in-user show --query id -o tsv)" \
  --assignee-principal-type User --role "Storage Blob Data Contributor" \
  --scope "$(az storage account show -g "$SRG" -n "$SA" --query id -o tsv)" -o none
echo "sandbox suffix: $SUF"
```

The role assignment can take a few minutes to apply. Until it does, `target` blocks with a permissions reason. Wait, then re-run it.

## 2. A sample repo bound to HCP

`app` and `net` each carry a `cloud {}` block, which is what an HCP-bound repo looks like. The checkout has no origin remote, so you give `discover` its URL with `path=url`.

```bash
mkdir -p repo/app repo/net backups seed

cat > repo/app/main.tf <<'EOF'
terraform {
  # State lives in HCP Terraform.
  cloud {
    organization = "contoso"
    workspaces {
      name = "app"
    }
  }
}

resource "terraform_data" "app" {
  input = "v1"
}
EOF

cat > repo/net/main.tf <<EOF
terraform {
  cloud {
    organization = "contoso"
    workspaces {
      name = "net"
    }
  }
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 4.0"
    }
  }
}

provider "azurerm" {
  features {}
}

resource "azurerm_resource_group" "net" {
  name     = "$RG"
  location = "centralus"
  tags     = { purpose = "groundstate-sandbox" }
}

resource "azurerm_user_assigned_identity" "api" {
  name                = "mi-api"
  resource_group_name = azurerm_resource_group.net.name
  location            = azurerm_resource_group.net.location
}
EOF

printf '.terraform/\n' > repo/.gitignore
git -C repo init -q && git -C repo add -A && git -C repo commit -qm "HCP-bound estate"
```

**Make the "HCP backup" for `app`.** You apply the same resource on a local backend and keep its state file. This stands in for a state export taken from HCP before the outage.

```bash
sed -n '/^resource/,$p' repo/app/main.tf > seed/main.tf
(cd seed && $ENG init -input=false >/dev/null && $ENG apply -auto-approve -input=false >/dev/null)
cp seed/terraform.tfstate backups/app.tfstate
```

## 3. The manifest

`source.type: offline` means groundstate never contacts HCP. `target.identity.clientId` is the future pipeline identity. M1 only records it, so a placeholder works.

```bash
cat > groundstate.yaml <<EOF
apiVersion: groundstate.dev/v1alpha1
kind: Migration
metadata:
  name: walkthrough
engine:
  name: $ENG
  version: $VER
source:
  type: offline
target:
  backend:
    subscriptionId: $ARM_SUBSCRIPTION_ID
    resourceGroup: $SRG
    storageAccount: $SA
  pipeline: github-actions
  identity:
    type: federated
    tenantId: $TENANT_ID
    clientId: 00000000-0000-0000-0000-000000000001
workspaces: []
EOF
$GS manifest validate
```

After each step below, look at what it recorded:

```bash
grep -E '^  - name:|phase:|reason:' groundstate.yaml
```

## 4. Discover and plan

```bash
$GS discover --repo "$WT/repo=https://github.com/contoso/estate" --backups backups; echo "exit $?"
```

**Expect:** two workspaces at `discovered`.
- `app` gets `strategy: move` and a `backup://` source, because a backup matched its name.
- `net` gets `strategy: reconstruct`, because there's no backup.
- Each gets a container named after the workspace and the key `terraform.tfstate`.

```bash
$GS plan; echo "exit $?"
```

**Expect:** exit 3.
- `app` is `planned`: the backup is real state from an engine version no newer than the pinned one.
- `net` is `blocked`: reconstruct needs `scope.resourceGroups`. groundstate never guesses where to look in Azure.

Give `net` its scope. This is the operator's decision. Add these lines under `net`, above its `status:`:

```yaml
    scope:
      subscription: <your subscription id>
      resourceGroups: [<value of $RG>]
```

Or with a one-liner:

```bash
python3 - "$ARM_SUBSCRIPTION_ID" "$RG" <<'PY'
import sys
sub, rg = sys.argv[1:]
s = open("groundstate.yaml").read()
i = s.index("name: net"); j = s.index("    status:", i)
open("groundstate.yaml", "w").write(s[:j] + f"    scope:\n      subscription: {sub}\n      resourceGroups: [{rg}]\n" + s[j:])
PY
$GS plan --workspace net; echo "exit $?"     # expect exit 0, net planned
```

## 5. Target (check-only in M1)

```bash
$GS target; echo "exit $?"
```

**Expect:** exit 3, both workspaces `blocked` because the container doesn't exist. `target` only lists blobs. It never creates, writes or leases anything, and `target --apply` doesn't exist until M2. So you create the containers yourself:

```bash
for c in app net; do az storage container create --account-name "$SA" -n "$c" --auth-mode login -o none; done
$GS target; echo "exit $?"     # expect exit 0, both targeted
```

The evidence (`evidence/<ws>/*-target.json`) lists what the check could **not** prove: write and lease access, and the pipeline identity's access.

## 6. The move path (`app`)

```bash
$GS move --workspace app; echo "exit $?"                        # expect moved
$GS move --workspace app; echo "exit $?"                        # idempotent: "target already holds this state"
$GS rewrite --checkout repo --workspace app; echo "exit $?"     # expect rewritten
git -C repo diff                                                # cloud {} became backend "azurerm"
git -C repo commit -qam "app: move to azurerm backend"
$GS verify run --checkout repo --workspace app; echo "exit $?"  # expect exit 0, verified
```

`rewrite` warns about `repo/app/main.tf:2`, the "State lives in HCP Terraform." comment, which is now false. It never edits or deletes comments; fixing it is your call. `rewrite` needs a clean work tree under the workspace path, which is why you commit before `verify`.

## 7. The reconstruct path (`net`)

```bash
$GS reconstruct --checkout repo --workspace net; echo "exit $?"
```

**Expect:** exit 0, "2 matched": the resource group and the identity. The phase stays `targeted` until the imports are applied. This writes `repo/net/groundstate_imports.tf` with one `import` block per match. It never writes resource config.

```bash
git -C repo add -A && git -C repo commit -qm "net: import blocks"
$GS reconstruct --apply-imports --checkout repo --workspace net; echo "exit $?"
```

**Expect:** exit 0, `reconstructed`.
- The committed imports file must match what `reconstruct` would generate now.
- Only an **import-only** plan is applied, and a re-plan must then be clean (ADR-0004).
- `init` writes `.terraform.lock.hcl`, so commit it before `rewrite`.

```bash
git -C repo add -A && git -C repo commit -qm "net: lock file"
$GS rewrite --checkout repo --workspace net && git -C repo commit -qam "net: move to azurerm backend"
$GS verify run --checkout repo --workspace net; echo "exit $?"  # expect exit 0, verified
```

## 8. Optional checks

**The drift safety net.** Change something in Azure that config doesn't know about, then verify again:

```bash
az group update -n "$RG" --set tags.drift=yes -o none
$GS verify run --checkout repo --workspace net; echo "exit $?"   # expect exit 2, failed, names azurerm_resource_group.net
az group update -n "$RG" --tags purpose=groundstate-sandbox -o none   # restore the original tags
$GS verify run --checkout repo --workspace net; echo "exit $?"   # expect exit 0, verified again
```

**Re-runs are safe.** With both workspaces verified, `$GS target` and `$GS plan` skip them and say why.

**Secrets inventory.** This one is read-only and names only (ADR-0008, proposed):

```bash
$GS secrets inventory --checkout repo --workspace app --workspace net
$GS secrets entra      # Graph directory read, plus Reader on the subscription; lists federated credentials trusting app.terraform.io
```

**Nothing leaks.** The backup's only value is `"v1"`, and it must not appear in evidence:

```bash
grep -rl '"v1"' evidence && echo "LEAK" || echo "no state value in evidence"
```

**JSON output.** Add `-o json` to any command to get machine-readable results.

## 9. Exit codes

The same codes apply to every command that records a phase.

| Code | Meaning |
| --- | --- |
| 0 | Every selected workspace reached the phase (or was skipped as already past it) |
| 1 | Tool or usage error. Nothing was recorded for the failing workspace |
| 2 | A workspace `failed`: a gate tripped, such as a dirty plan or a service error |
| 3 | A workspace is `blocked` and needs a human. The reason is in `status.reason` |

A `failed` or `blocked` workspace records `lastGoodPhase`. Fix the cause and re-run the same command; it resumes there.

## 10. Teardown

```bash
az role assignment delete --assignee "$(az ad signed-in-user show --query id -o tsv)" \
  --scope "$(az storage account show -g "$SRG" -n "$SA" --query id -o tsv)"
az group delete -n "$RG"  --yes --no-wait
az group delete -n "$SRG" --yes --no-wait
rm -rf "$WT"
```

## What this does not cover yet

- **HCP-mode `discover` and `hcp://` state sources.** Not built yet.
- **Provisioning** the storage account, containers, federated credential and pipeline (`target --apply`, M2). It waits on the ADR-0004 question in spec §9.
- **A pipeline run** under the federated identity. M1 runs as you (`az login`).
- **`report`**, the evidence pack (M4).
