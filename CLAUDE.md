# Logging Camp

- Run `make test` before committing.
- After changing dependencies, run `make notices` and commit `THIRD_PARTY_NOTICES.txt`. CI fails when it's out of date.
- The dashboard must stay locked by default. Never make a route readable or writable without `requireUI` or `requireKey`.

## Library waiting rule

Follow "Updating libraries" in CONTRIBUTING.md whenever you add or update a Go module, the Go version, a Docker image, a GitHub Action or `BUILDKIT_IMAGE`:

- Wait 7 days after a patch release, 14 after a minor release, and 30 after a major release. Security fixes are exempt.
- Check the release date before choosing a version. For Go modules, read `https://proxy.golang.org/<module>/@v/<version>.info`. For GitHub Actions and other GitHub projects, use `gh api repos/<owner>/<repo>/releases`. Pick the newest version that has waited long enough, not simply the latest.
- Pin GitHub Actions by full commit ID with a `# vX.Y.Z` comment, and Docker images by digest.
- Prefer the standard library. A new library needs an MIT, BSD, ISC or Apache 2.0 license.
