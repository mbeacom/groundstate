# state testdata

`opentofu_encrypted_state.json`: written by OpenTofu 1.13.11 with state encryption (pbkdf2 + aes_gcm, passphrase `groundstate-test-fixture-only`). It holds one `terraform_data` resource and nothing sensitive. Named `.json` because `.gitignore` excludes `*.tfstate`.

`terraform_show_json.json`, `tofu_show_json.json`: `show -json` output from Terraform 1.13.3 and OpenTofu 1.13.11 for one `terraform_data` with input `"fixture"` (the same shape as HCP's `hosted-json-state-download-url`).

`terraform_backend_config.json`, `tofu_backend_config.json`: `.terraform/terraform.tfstate` backend records written by each engine after `init -migrate-state` to a local backend.
