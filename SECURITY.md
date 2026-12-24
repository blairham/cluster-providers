# Security Policy

## What cluster-providers can do

cluster-providers is a library: it runs **as the program that embeds it**, with that program's
access to docker and to the clusters it is pointed at. What it does:

- **It reads only the files and values it is given.** It never reads `$KUBECONFIG`, the
  environment, the working directory or the home directory; the caller passes a kubeconfig path
  in. A child process it starts gets an explicit environment, never the inherited one.
- **It creates, changes and deletes clusters and objects**, but deletes only what carries its
  ownership labels, and never changes the current kube context.
- **It verifies TLS.** A session to a cluster, a virtual one included, verifies the server against
  that cluster's CA; skip-verify is never a fallback.
- **It keeps credentials out of its output.** No error, event or description it returns contains a
  token, key or kubeconfig.

## Supported versions

cluster-providers is pre-stable (`v0.x`). Only the latest release receives fixes.

## Verifying a release

Releases are signed with [cosign](https://github.com/sigstore/cosign) keyless signing: the signature is tied to the
GitHub Actions workflow that built the release, not to a key someone could leak. `.github/workflows/release.yml`
runs the shared workflow in [blairham/.github](https://github.com/blairham/.github)
(`.github/workflows/go-release.yml`), so the signing identity is that shared workflow; the certificate also names this
repository. A release is built by a workflow running on `main` (release-please merges and tags, then calls it), so
the certificate names `main` as its ref and the release's commit as its SHA: pin the SHA, which ties the signature to
exactly that tag.

`checksums.txt` is signed; it lists the digest of the source archive. Verify the signature, then the archive against
it:

```sh
VERSION=v0.0.0
SHA=$(gh api "repos/blairham/cluster-providers/commits/$VERSION" --jq .sha)
cosign verify-blob \
  --certificate-identity-regexp '^https://github\.com/blairham/\.github/\.github/workflows/go-release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository blairham/cluster-providers \
  --certificate-github-workflow-sha "$SHA" \
  --bundle checksums.txt.sigstore.json checksums.txt
sha256sum --check --ignore-missing checksums.txt
```

Go modules are also pinned by the [Go checksum database](https://sum.golang.org): `go get` refuses a tag whose
content changed.

## Reporting a vulnerability

Report it privately through
[Security → Report a vulnerability](https://github.com/blairham/cluster-providers/security/advisories/new),
not in a public issue.
