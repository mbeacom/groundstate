# Security

groundstate handles Terraform state, which routinely contains secrets (database passwords, keys, tokens).

- **Do not** attach real state files, plans, evidence packs, or logs to issues or PRs. Use the fixtures in `testdata/`, which are synthetic.
- Report vulnerabilities privately to repo owner via email. Please don't open a public issue.
