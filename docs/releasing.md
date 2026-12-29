# Releasing groundstate

Pushing a `v*` tag publishes a release. Nothing else does.

## Cut a release

1. Check that the latest [`go` run on `main`](https://github.com/mbeacom/groundstate/actions/workflows/go.yml?query=branch%3Amain) is green.
2. Tag `main` and push the tag:

   ```bash
   git fetch origin
   git tag -a vX.Y.Z -m vX.Y.Z origin/main
   git push origin vX.Y.Z
   ```

3. Watch the [`release` workflow](https://github.com/mbeacom/groundstate/actions/workflows/release.yml).

Use a version such as `v0.1.0-rc.1` for a trial run. Every release is marked as a pre-release until `prerelease` changes in [`.goreleaser.yaml`](../.goreleaser.yaml) at v1.

## What the workflow does

1. Fails if the tagged commit is not on `main`.
2. Runs every job in `go.yml`: tests, both engines, and a trial build.
3. Builds macOS and Linux (amd64, arm64) and Windows (amd64) with GoReleaser, writes an SBOM per archive, signs `checksums.txt` with cosign, and creates the GitHub Release. Signing uses the workflow's own identity, so there is no key to manage.

## Restrict who can release

Anyone who can push a `v*` tag can publish a release. The `on-main` check only catches mistakes, because a tag runs the copy of `release.yml` in its own commit, which could have the check removed. To enforce it, add a [tag ruleset](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository) for `v*` that restricts creating, updating and deleting tags to the maintainer.

## Try the build locally

This publishes nothing. Output goes to `dist/`, which git ignores.

```bash
go run github.com/goreleaser/goreleaser/v2@v2.20.7 release --snapshot --clean --skip=sign,sbom
```

## If a release fails

- **A temporary failure, and nothing was published:** re-run the failed jobs.
- **The tag is on a commit that is not on `main`:** leave the tag, and release the next version from `main`.
- **A partial GitHub Release exists:** delete the release but keep the tag, then re-run the failed jobs.
- **The code has to change:** fix it on `main` and release a new patch version.

Never move or reuse a pushed tag. The Go module proxy may already have cached it, and `go install` would then disagree with the release.

## Maintenance

Dependabot updates the pinned actions, but not the GoReleaser version. That is set in `go.yml`, `release.yml` and the command above; change all three together.
