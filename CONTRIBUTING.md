# Contributing to Logging Camp

Bug reports and ideas are welcome. Open an issue on GitHub. To report a security problem, follow [SECURITY.md](SECURITY.md) instead, so it stays private until it's fixed.

Code changes are welcome too, with one extra step the first time.

## The contributor agreement

Logging Camp comes in two versions: a free self-hosted one and a paid hosted one, Logging Camp Cloud. Its license doesn't let anyone offer it as a hosted service. Without an agreement, that limit could stop me from using your code in the hosted version.

The [contributor agreement](CLA.md) fixes this. It lets me use your change in both versions. You keep the rights to your own code and can use it anywhere else.

Before I merge your first pull request, add this comment to it:

```text
I have read the Logging Camp CLA and I agree to it.
```

You only need to do this once.

## Before you open a pull request

- Run `make test` and make sure it passes.
- Keep each pull request to one change, and say why it's needed.
- If you changed dependencies, run `make notices` and commit the updated `THIRD_PARTY_NOTICES.txt`.

## Updating libraries

A new release of a library can carry a bug, or, rarely, code planted by an attacker. Such problems are usually found within days. So Logging Camp waits before using a new release of anything it depends on: Go libraries, the Go version, Docker base images and GitHub Actions.

- Wait 7 days after a patch release, such as 1.2.3 to 1.2.4.
- Wait 14 days after a minor release, such as 1.2 to 1.3.
- Wait 30 days after a major release, such as 1.x to 2.0.
- Security fixes don't wait. Take them as soon as they're out, after reading the advisory.

Dependabot follows these waits on its own. Once a week it opens one pull request for each kind of dependency. For GitHub Actions and Docker images it can't set a separate wait for each kind of release, so it waits 30 days for all of them. It can't see two things, so update these by hand under the same rule: the image builder in the release workflow (`BUILDKIT_IMAGE`), and the security checker in the Makefile (`GOVULNCHECK`).

The Test workflow runs `govulncheck` on every change and once a week. It reports known security holes in the libraries and in the Go version itself, which Dependabot doesn't watch. When it fails, update whatever it names right away, since security fixes don't wait. Run `make vulncheck` to check locally.

Pin exact versions, so a build always uses what was reviewed:

- Go libraries are pinned by `go.sum`, and the Go version by the `toolchain` line in `go.mod`.
- GitHub Actions are pinned by full commit ID, with the version in a comment.
- Docker images are pinned by digest, as in `golang:1.27.4@sha256:…`.

Before adding a new library, check that the standard library can't do the job. Its license must be MIT, BSD, ISC or Apache 2.0. Ask first if it's anything else.
