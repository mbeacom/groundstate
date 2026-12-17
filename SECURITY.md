# Security

groundstate handles Terraform state, which routinely contains secrets (database passwords, keys, tokens).

- **Do not** attach real state files, plans, evidence packs, or logs to issues or PRs. Use the fixtures in `testdata/`, which are synthetic.
## Reporting a vulnerability

Report it privately through GitHub's private vulnerability reporting: open the repository's **Security** tab and choose **Report a vulnerability** ([direct link](https://github.com/mbeacom/groundstate/security/advisories/new)). Please don't open a public issue or pull request for a security problem.

groundstate is a pre-alpha personal project, maintained on a best-effort basis. There is no bug bounty.
