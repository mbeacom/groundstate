# Plan JSON fixtures

Real `terraform show -json <planfile>` output from Terraform 1.13.3 (format_version 1.2), generated against `terraform_data` resources with a local backend. They are synthetic and contain no secrets (`SECURITY.md`). Keys are sorted with `jq -S` for stable diffs.

| File | What the plan contains |
| --- | --- |
| `clean.json` | five unchanged resources |
| `dirty.json` | `create`, `update`, `["delete","create"]` (replace), `delete`, `forget` (from a `removed` block with `destroy = false`), one no-op |
| `import_only.json` | one no-op import, four unchanged |
| `import_update.json` | one no-op import, plus one import whose actions are `["update"]` |
| `output_only.json` | an output value change, no resource changes |

To regenerate, apply a config with those resources, edit it to produce each case, then run `terraform plan -out=p.tfplan && terraform show -json p.tfplan`. Record the Terraform version here when you do.
