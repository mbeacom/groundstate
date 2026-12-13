# state testdata

`opentofu_encrypted_state.json`: written by OpenTofu 1.13.11 with state encryption (pbkdf2 + aes_gcm, passphrase `groundstate-test-fixture-only`). It holds one `terraform_data` resource and nothing sensitive. Named `.json` because `.gitignore` excludes `*.tfstate`.
